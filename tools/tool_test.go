package tools

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func allTools(t *testing.T) map[string]*server.ServerTool {
	t.Helper()
	s := server.NewMCPServer("test", "1")
	Register(s, Deps{
		IsAuthenticated: func() bool { return false },
		RefreshIfNeeded: func(context.Context) error { return nil },
		GetClient:       func() (*appie.Client, error) { return nil, fmt.Errorf("no client") },
	})
	return s.ListTools()
}

// TestToolAnnotations lists every tool with its hints. A wrong hint can make a
// client change something without asking the user.
func TestToolAnnotations(t *testing.T) {
	want := map[string]string{}
	for kind, names := range map[string]string{
		"read": `ah_get_bonus_box ah_get_bonus_group_products ah_get_bonus_offers ah_get_cart ah_get_delivery_slots
			ah_get_favorite_list_items ah_get_favorite_lists ah_get_frequent_items ah_get_last_chance_items ah_get_member_profile
			ah_get_order_details ah_get_orders ah_get_overview ah_get_previously_bought ah_get_products ah_get_receipt_details ah_get_receipts
			ah_get_recipe ah_get_server_info ah_get_shopping_list ah_search_products ah_search_recipes ah_search_stores`,
		"add":    `ah_add_free_text_to_shopping_list ah_add_recipe_to_shopping_list ah_add_to_favorite_list ah_add_to_shopping_list`,
		"switch": `ah_check_shopping_list_items ah_login`,
		"change": `ah_activate_bonus_box_offers ah_clear_cart ah_clear_favorite_list ah_clear_shopping_list ah_favorite_list_to_order ah_logout
			ah_remove_from_favorite_list ah_remove_from_shopping_list ah_reopen_order ah_revert_order ah_shopping_list_to_order ah_update_cart_items`,
	} {
		for _, name := range strings.Fields(names) {
			want[name] = kind
		}
	}
	// readOnly, destructive, idempotent
	kinds := map[[3]bool]string{{true, false, true}: "read", {false, false, false}: "add", {false, false, true}: "switch", {false, true, true}: "change"}
	got := map[string]string{}
	for name, tool := range allTools(t) {
		a := tool.Tool.Annotations
		got[name] = kinds[[3]bool{*a.ReadOnlyHint, *a.DestructiveHint, *a.IdempotentHint}]
		if a.Title == "" || tool.Tool.Description == "" {
			t.Errorf("%s has no title or description", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			t.Errorf("%s: got %q, want %q", name, got[name], want[name])
		}
		delete(got, name)
	}
	for name, kind := range got {
		t.Errorf("%s (%s) is not in this test", name, kind)
	}
}

// TestToolTexts checks that descriptions name only tools that exist.
func TestToolTexts(t *testing.T) {
	tools := allTools(t)
	texts := map[string]string{"instructions": Instructions}
	for name, tool := range tools {
		texts[name] = tool.Tool.Description + fmt.Sprint(tool.Tool.InputSchema.Properties)
	}
	for where, text := range texts {
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') }) {
			if strings.HasPrefix(word, "ah_") && tools[word] == nil {
				t.Errorf("%s mentions %s, which does not exist", where, word)
			}
		}
	}
}

// TestREADME checks that the tables in the README list every tool.
func TestREADME(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	tools := allTools(t)
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(ah_\\w+)` \\|").FindAllSubmatch(readme, -1) {
		listed[string(m[1])] = true
		if tools[string(m[1])] == nil {
			t.Errorf("README.md lists %s, which does not exist", m[1])
		}
	}
	for name := range tools {
		if !listed[name] {
			t.Errorf("README.md does not list %s", name)
		}
	}
}

func TestAddToolNeedsLogin(t *testing.T) {
	for name, tool := range allTools(t) {
		if name == "ah_login" || name == "ah_logout" || name == "ah_get_server_info" {
			continue
		}
		res, err := tool.Handler(context.Background(), mcp.CallToolRequest{})
		if err != nil || !res.IsError || !strings.Contains(res.Content[0].(mcp.TextContent).Text, "ah_login") {
			t.Errorf("%s without a login: %+v, %v", name, res, err)
		}
	}
}

func TestListArg(t *testing.T) {
	for _, tc := range []struct {
		arg  any
		want string
	}{
		{nil, "[]"}, {"", "[]"}, {"[1, 2]", "[1 2]"}, {[]any{1.0, 2.0}, "[1 2]"},
		{"1", "error"}, {[]any{"x"}, "error"}, {[]any{1.5}, "error"}, {map[string]any{}, "error"},
	} {
		req := mcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"ids": tc.arg}
		got, err := listArg[int](req, "ids")
		if text := fmt.Sprint(got); (err != nil) != (tc.want == "error") || err == nil && text != tc.want {
			t.Errorf("%v: got %v, %v", tc.arg, got, err)
		}
	}
}

func TestQuantityItemsRejectsTheWholeCall(t *testing.T) {
	for _, items := range []string{`[]`, `[{"product_id":1,"quantity":1},{"product_id":2}]`, `[{"product_id":1,"quantity":0}]`, `[{"quantity":1}]`, `[{"product_id":1,"quantity":100}]`} {
		s, reqs := fakeAH(t, shoppingListHandler)
		if text, isErr := callTool(t, s, "ah_add_to_shopping_list", map[string]any{"items": items}); !isErr || len(*reqs) != 0 {
			t.Errorf("%s: %d requests, %s", items, len(*reqs), text)
		}
	}
}

func TestLimitArg(t *testing.T) {
	for _, tc := range []struct {
		arg  any
		want int
	}{{nil, 10}, {5, 5}, {"5", 5}, {0, 1}, {-1, 1}, {99, 30}} {
		var req mcp.CallToolRequest
		if tc.arg != nil {
			req.Params.Arguments = map[string]any{"limit": tc.arg}
		}
		if got := limitArg(req, 10, 30); got != tc.want {
			t.Errorf("limit %v: got %d, want %d", tc.arg, got, tc.want)
		}
	}
}
