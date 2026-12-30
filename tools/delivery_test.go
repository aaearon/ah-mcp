package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/server"
)

type gqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func fakeGraphQL(t *testing.T, register func(*server.MCPServer, Deps), handle func(gqlRequest) string) *server.MCPServer {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req gqlRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("bad request body %q: %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, handle(req))
	}))
	t.Cleanup(ts.Close)
	client := appie.New(appie.WithBaseURL(ts.URL))
	s := server.NewMCPServer("test", "test")
	register(s, Deps{
		GetClient:       func() (*appie.Client, error) { return client, nil },
		IsAuthenticated: func() bool { return true },
		RefreshIfNeeded: func(context.Context) error { return nil },
	})
	return s
}

const memberAddressJSON = `{"street":"Dorpsstraat","houseNumber":12,"postalCode":"1234AB","city":"Utrecht"}`

func deliveryServer(t *testing.T, address, slots string, vars *map[string]any) *server.MCPServer {
	t.Helper()
	return fakeGraphQL(t, RegisterDeliveryTools, func(r gqlRequest) string {
		if strings.Contains(r.Query, "orderDeliverySlots") {
			if vars != nil {
				*vars = r.Variables
			}
			return `{"data":{"orderDeliverySlots":` + slots + `}}`
		}
		return `{"data":{"member":{"id":1,"address":` + address + `}}}`
	})
}

const slotsJSON = `[
 {"date":"2026-12-30T23:00:00.000Z","isFullyBooked":false,"slots":[
  {"startTime":"2026-12-31T06:00:00.000Z","endTime":"2026-12-31T07:00:00.000Z","isFullyBooked":false,"serviceCharge":{"defaultPrice":{"amount":4.95},"price":{"amount":4.95}},"nudgeType":["SUSTAINABLE"]},
  {"startTime":"2026-12-31T07:00:00.000Z","endTime":"2026-12-31T08:00:00.000Z","isFullyBooked":true,"serviceCharge":null,"nudgeType":null},
  {"startTime":"2026-12-31T08:00:00.000Z","endTime":"2026-12-31T09:00:00.000Z","isFullyBooked":false,"serviceCharge":{"defaultPrice":{"amount":4.95},"price":{"amount":2.5}},"nudgeType":[]}]},
 {"date":"2026-12-31T23:00:00.000Z","isFullyBooked":true,"slots":[
  {"startTime":"2027-01-01T06:00:00.000Z","endTime":"2027-01-01T07:00:00.000Z","isFullyBooked":true,"serviceCharge":{"defaultPrice":null,"price":null},"nudgeType":[]}]}]`

func parseSlots(t *testing.T, s string) []ahSlotDay {
	t.Helper()
	var days []ahSlotDay
	if err := json.Unmarshal([]byte(s), &days); err != nil {
		t.Fatal(err)
	}
	return days
}

// assertJSON compares got (a JSON string or a marshalable value) with want.
func assertJSON(t *testing.T, got any, want string) {
	t.Helper()
	data, ok := got.(string)
	if !ok {
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		data = string(b)
	}
	var g, w any
	if err := json.Unmarshal([]byte(data), &g); err != nil {
		t.Fatalf("not JSON: %s", data)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got  %s\nwant %s", data, want)
	}
}

func TestFormatDeliverySlots(t *testing.T) {
	got, err := formatDeliverySlots(parseSlots(t, slotsJSON), "", true, 7)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, got, `[
	 {"date":"2026-12-31","weekday":"Thursday","fully_booked":false,"slots":[
	  {"start":"07:00","end":"08:00","available":true,"price":4.95,"sustainable":true},
	  {"start":"09:00","end":"10:00","available":true,"price":2.5,"regular_price":4.95}]},
	 {"date":"2027-01-01","weekday":"Friday","fully_booked":true,"slots":[]}]`)

	got, err = formatDeliverySlots(parseSlots(t, slotsJSON), "2027-01-01", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, got, `[{"date":"2027-01-01","weekday":"Friday","fully_booked":true,"slots":[{"start":"07:00","end":"08:00","available":false}]}]`)

	got, err = formatDeliverySlots(parseSlots(t, slotsJSON), "", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Slots) != 3 || got[0].Slots[1].Available {
		t.Errorf("got %+v", got)
	}
}

func TestFormatDeliverySlotsSummerTime(t *testing.T) {
	got, err := formatDeliverySlots(parseSlots(t, `[{"date":"2027-06-30T22:00:00.000Z","slots":[
	 {"startTime":"2027-07-01T06:00:00.000Z","endTime":"2027-07-01T07:00:00.000Z"}]}]`), "2027-07-01", true, 7)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, got, `[{"date":"2027-07-01","weekday":"Thursday","fully_booked":false,"slots":[{"start":"08:00","end":"09:00","available":true}]}]`)
}

func TestFormatDeliverySlotsUnknownDate(t *testing.T) {
	_, err := formatDeliverySlots(parseSlots(t, slotsJSON), "2027-02-01", true, 7)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, date := range []string{"2027-02-01", "2026-12-31", "2027-01-01"} {
		if !strings.Contains(err.Error(), date) {
			t.Errorf("%q does not mention %s", err, date)
		}
	}
}

func TestDeliverySlotsTool(t *testing.T) {
	var vars map[string]any
	s := deliveryServer(t, memberAddressJSON, slotsJSON, &vars)
	text, isErr := callTool(t, s, "ah_get_delivery_slots", map[string]any{"days": "1", "available_only": "false"})
	if isErr {
		t.Fatal(text)
	}
	assertJSON(t, vars, `{"address":{"city":"Utrecht","countryCode":"NL","houseNumber":12,"postalCode":"1234AB","street":"Dorpsstraat"}}`)
	var got []deliveryDay
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Slots) != 3 {
		t.Errorf("got %s", text)
	}
	if strings.Contains(text, "Dorpsstraat") || strings.Contains(text, "1234AB") {
		t.Errorf("address leaked: %s", text)
	}

	text, isErr = callTool(t, s, "ah_get_delivery_slots", map[string]any{"days": "0"})
	if isErr {
		t.Fatal(text)
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil || len(got) != 1 || len(got[0].Slots) != 2 {
		t.Errorf("days clamps to 1 and booked slots are hidden by default, got %s", text)
	}
}

func TestDeliverySlotsToolSendsHouseNumberExtraAndCountry(t *testing.T) {
	var vars map[string]any
	s := deliveryServer(t, `{"street":"Meir","houseNumber":1,"houseNumberExtra":"A","postalCode":"2000","city":"Antwerpen","countryCode":"BE"}`, `[]`, &vars)
	text, isErr := callTool(t, s, "ah_get_delivery_slots", nil)
	if isErr || !strings.Contains(text, "no delivery slots") {
		t.Errorf("got %q isErr=%v", text, isErr)
	}
	assertJSON(t, vars, `{"address":{"city":"Antwerpen","countryCode":"BE","houseNumber":1,"houseNumberExtra":"A","postalCode":"2000","street":"Meir"}}`)
}

func TestDeliverySlotsToolIncompleteAddress(t *testing.T) {
	for _, address := range []string{
		`null`,
		`{"houseNumber":12,"postalCode":"1234AB","city":"Utrecht"}`,
		`{"street":"Dorpsstraat","postalCode":"1234AB","city":"Utrecht"}`,
		`{"street":"Dorpsstraat","houseNumber":12,"city":"Utrecht"}`,
		`{"street":"Dorpsstraat","houseNumber":12,"postalCode":"1234AB"}`,
	} {
		var vars map[string]any
		s := deliveryServer(t, address, slotsJSON, &vars)
		text, isErr := callTool(t, s, "ah_get_delivery_slots", nil)
		if !isErr || !strings.Contains(text, "complete address") || vars != nil {
			t.Errorf("%s: got %q isErr=%v", address, text, isErr)
		}
	}
}

func TestDeliverySlotsToolRejectsBadDate(t *testing.T) {
	s := deliveryServer(t, memberAddressJSON, slotsJSON, nil)
	text, isErr := callTool(t, s, "ah_get_delivery_slots", map[string]any{"date": "tomorrow"})
	if !isErr || !strings.Contains(text, "YYYY-MM-DD") {
		t.Errorf("got %q isErr=%v", text, isErr)
	}
}
