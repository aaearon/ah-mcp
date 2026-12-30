package tools

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterShoppingListTools registers the tools for the main shopping list.
func RegisterShoppingListTools(s *server.MCPServer, deps Deps) {
	registerGetShoppingList(s, deps)
	registerAddToShoppingList(s, deps)
	registerAddFreeTextToShoppingList(s, deps)
	registerRemoveFromShoppingList(s, deps)
	registerCheckShoppingListItems(s, deps)
	registerClearShoppingList(s, deps)
	registerShoppingListToOrder(s, deps)
}

// mainListItem is an item of the main shopping list (v2 API).
type mainListItem struct {
	ListItemID     int    `json:"listItemId"`
	Position       int    `json:"position"`
	Quantity       int    `json:"quantity"`
	StrikedThrough bool   `json:"strikedthrough"`
	Type           string `json:"type"`
	OriginCode     string `json:"originCode"`
	Description    string `json:"description"`
	ProductDetails struct {
		Product struct {
			WebshopID int    `json:"webshopId"`
			Title     string `json:"title"`
		} `json:"product"`
	} `json:"productDetails"`
}

// listPatchItem is the PATCH form of a main list item; quantity 0 deletes it.
type listPatchItem struct {
	ProductID     int    `json:"productId,omitempty"`
	Description   string `json:"description"`
	Quantity      int    `json:"quantity"`
	Type          string `json:"type"`
	OriginCode    string `json:"originCode"`
	StrikeThrough bool   `json:"strikeThrough"`
}

// patch returns the PATCH item that sets the quantity and ticked-off state of it.
// AH answers 400 to an empty type or originCode, yet omits both when the list is
// read, so default them to the values that appie-go's AddToShoppingList writes.
func (it mainListItem) patch(quantity int, strikeThrough bool) listPatchItem {
	return listPatchItem{
		ProductID:     it.ProductDetails.Product.WebshopID,
		Description:   cmp.Or(it.Description, it.ProductDetails.Product.Title),
		Quantity:      quantity,
		Type:          cmp.Or(it.Type, "SHOPPABLE"),
		OriginCode:    cmp.Or(it.OriginCode, "PRD"),
		StrikeThrough: strikeThrough,
	}
}

func (it mainListItem) title() string {
	return cmp.Or(it.ProductDetails.Product.Title, it.Description)
}

// orderModeError explains AH's refusal of shopping list calls while a delivery
// order is active.
func orderModeError(err error) error {
	if err != nil && strings.Contains(err.Error(), "Server in order mode") {
		return fmt.Errorf("the shopping list is part of the active order now; use ah_get_cart and ah_update_cart_items instead (%w)", err)
	}
	return err
}

func getMainShoppingList(ctx context.Context, c *appie.Client) ([]mainListItem, error) {
	var resp struct {
		Items []mainListItem `json:"items"`
	}
	if err := c.DoRequest(ctx, "GET", "/mobile-services/shoppinglist/v2/items", nil, &resp); err != nil {
		return nil, orderModeError(err)
	}
	return resp.Items, nil
}

func patchMainShoppingList(ctx context.Context, c *appie.Client, items []listPatchItem) error {
	body := map[string]any{"items": items}
	return orderModeError(c.DoRequest(ctx, "PATCH", "/mobile-services/shoppinglist/v2/items", body, nil))
}

// listSelectors reads the product_ids and names arguments. Names are for free-text
// items.
func listSelectors(req mcp.CallToolRequest) (productIDs []int, names []string, err error) {
	if productIDs, err = listArg[int](req, "product_ids"); err != nil {
		return nil, nil, err
	}
	names, err = listArg[string](req, "names")
	return productIDs, slices.DeleteFunc(names, func(n string) bool { return n == "" }), err
}

// selectListItems returns the items that have one of the product ids or names,
// and the ids and names that no item has. Names match descriptions, ignoring
// case; with freeTextOnly those of items without a product only.
func selectListItems(items []mainListItem, productIDs []int, names []string, freeTextOnly bool) (selected []mainListItem, missing []string) {
	wantID := map[int]bool{}
	for _, pid := range productIDs {
		wantID[pid] = true
	}
	wantName := map[string]bool{}
	for _, n := range names {
		wantName[strings.ToLower(n)] = true
	}

	foundID := map[int]bool{}
	foundName := map[string]bool{}
	for _, it := range items {
		pid := it.ProductDetails.Product.WebshopID
		name := strings.ToLower(it.Description)
		byID := pid > 0 && wantID[pid]
		byName := wantName[name] && (!freeTextOnly || pid == 0)
		if byID {
			foundID[pid] = true
		}
		if byName {
			foundName[name] = true
		}
		if byID || byName {
			selected = append(selected, it)
		}
	}

	for _, pid := range productIDs {
		if !foundID[pid] {
			missing = append(missing, fmt.Sprintf("product %d", pid))
		}
	}
	for _, n := range names {
		if !foundName[strings.ToLower(n)] {
			missing = append(missing, n)
		}
	}
	return selected, missing
}

func listTitles(items []mainListItem) string {
	titles := make([]string, 0, len(items))
	for _, it := range items {
		titles = append(titles, it.title())
	}
	return strings.Join(titles, ", ")
}

// withMissing appends the requested ids and names that are not on the list.
func withMissing(result string, missing []string) string {
	if len(missing) == 0 {
		return result
	}
	return fmt.Sprintf("%s. Not on the list: %s.", result, strings.Join(missing, ", "))
}

// addToMainShoppingList adds products, by id, to what is already on the list. AH
// sets quantities instead of adding to them, so it gets the new totals. Ticked-off
// items are bought already and do not count.
func addToMainShoppingList(ctx context.Context, c *appie.Client, quantities map[int]int) error {
	current, err := getMainShoppingList(ctx, c)
	if err != nil {
		return err
	}
	totals := maps.Clone(quantities)
	for _, it := range current {
		if id := it.ProductDetails.Product.WebshopID; totals[id] > 0 && !it.StrikedThrough {
			totals[id] += it.Quantity
		}
	}
	items := make([]appie.ListItem, 0, len(totals))
	for _, id := range slices.Sorted(maps.Keys(totals)) {
		items = append(items, appie.ListItem{ProductID: id, Quantity: totals[id]})
	}
	return orderModeError(c.AddToShoppingList(ctx, items))
}

// pricedItem is an item of the list as ah_get_shopping_list shows it. Price is the
// regular price of one.
type pricedItem struct {
	Position       int     `json:"position"`
	ItemID         int     `json:"item_id,omitempty"`
	Name           string  `json:"name"`
	ProductID      int     `json:"product_id,omitempty"`
	Quantity       int     `json:"quantity"`
	Checked        bool    `json:"checked,omitempty"`
	Unit           string  `json:"unit,omitempty"`
	Price          float64 `json:"price,omitempty"`
	BonusPrice     float64 `json:"bonus_price,omitempty"`
	IsBonus        bool    `json:"is_bonus,omitempty"`
	BonusMechanism string  `json:"bonus_mechanism,omitempty"`
}

// pricedList is the list with the cost of what is not ticked off yet.
type pricedList struct {
	Items           []pricedItem `json:"items"`
	Total           float64      `json:"total"`
	RegularTotal    float64      `json:"regular_total"`
	TotalIsEstimate bool         `json:"total_is_estimate"`
	Unpriced        int          `json:"unpriced"`
}

// priceShoppingList adds the prices of the products to the items and totals them.
// It adds up in cents to keep floating point noise out of the totals.
func priceShoppingList(items []mainListItem, products []appie.Product) pricedList {
	byID := make(map[int]appie.Product, len(products))
	for _, p := range products {
		byID[p.ID] = p
	}

	list := pricedList{Items: make([]pricedItem, 0, len(items))}
	var total, regularTotal int
	for _, it := range items {
		e := pricedItem{
			Position:  it.Position,
			ItemID:    it.ListItemID,
			Name:      it.title(),
			ProductID: it.ProductDetails.Product.WebshopID,
			Quantity:  it.Quantity,
			Checked:   it.StrikedThrough,
		}
		if p, ok := byID[e.ProductID]; ok && e.ProductID > 0 {
			price, bonusPrice := prices(p)
			e.Unit, e.Price, e.IsBonus, e.BonusMechanism = p.UnitSize, price, p.IsBonus, p.BonusMechanism
			// AH can have no price for a multi-buy deal; appie-go then gives 0 or
			// the regular price.
			if bonusPrice > 0 && bonusPrice < price {
				e.BonusPrice = bonusPrice
			}
		}
		list.Items = append(list.Items, e)

		switch {
		case e.Checked:
		case e.Price == 0:
			list.Unpriced++
		default:
			regular := int(math.Round(e.Price * 100))
			now := regular
			if e.BonusPrice > 0 {
				now = int(math.Round(e.BonusPrice * 100))
			}
			total += e.Quantity * now
			regularTotal += e.Quantity * regular
			list.TotalIsEstimate = list.TotalIsEstimate || e.IsBonus
		}
	}
	list.Total, list.RegularTotal = float64(total)/100, float64(regularTotal)/100
	return list
}

// --- ah_get_shopping_list ---

func registerGetShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_shopping_list",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: View Shopping List"),
		mcp.WithDescription(
			"Get the contents of your Albert Heijn shopping list: item names, quantities, product IDs, "+
				"prices and bonus. total is the cost of what is still to be bought (not ticked off), "+
				"regular_total the same without bonus; unpriced counts the items left out of both. "+
				"With total_is_estimate the total only approximates multi-buy deals such as \"2+1 gratis\". "+
				"For cheaper choices use ah_get_bonus_group_products or ah_search_products with bonus=true.",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		// Read from the v2 shopping list endpoint — the same place AddToShoppingList
		// writes to. The v3 /lists endpoint returns "Mijn Lijstjes" (saved favorite
		// lists), which is a separate feature in the AH app and unrelated to the
		// main Boodschappenlijst.
		items, err := getMainShoppingList(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get shopping list: %v", err)), nil
		}

		var ids []int
		for _, it := range items {
			if id := it.ProductDetails.Product.WebshopID; id > 0 {
				ids = append(ids, id)
			}
		}
		products, err := c.GetProductsByIDs(ctx, ids) // no request if ids is empty
		if err != nil {
			LogWarn("ah_get_shopping_list", "no prices: %v", err)
		}
		return jsonResult(priceShoppingList(items, products))
	})
}

// --- ah_add_to_shopping_list ---

func registerAddToShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_add_to_shopping_list",
		addingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Add to Shopping List"),
		mcp.WithDescription(
			"Add one or more products to your Albert Heijn shopping list. "+
				"Pass an array of items, each with product_id (int) and quantity (int). "+
				"Returns confirmation listing the names of successfully added products.",
		),
		mcp.WithArray("items",
			mcp.Required(),
			mcp.Description(`Products to add, e.g. [{"product_id": 123456, "quantity": 2}]`),
			mcp.Items(quantityItemSchema(1)),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		items, err := quantityItems(req, 1)
		if err != nil {
			return errResult(err.Error()), nil
		}

		quantities := map[int]int{}
		for _, it := range items {
			quantities[it.ProductID] += *it.Quantity
		}
		if err := addToMainShoppingList(ctx, c, quantities); err != nil {
			return errResult(fmt.Sprintf("Failed to add items: %v", err)), nil
		}

		// The names are only for the confirmation.
		names := map[int]string{}
		if products, err := c.GetProductsByIDs(ctx, slices.Sorted(maps.Keys(quantities))); err == nil {
			for _, p := range products {
				names[p.ID] = p.Title
			}
		}
		added := make([]string, 0, len(quantities))
		for _, id := range slices.Sorted(maps.Keys(quantities)) {
			added = append(added, fmt.Sprintf("%s (x%d)", cmp.Or(names[id], fmt.Sprintf("Product %d", id)), quantities[id]))
		}
		return mcp.NewToolResultText("Added to shopping list: " + strings.Join(added, ", ")), nil
	})
}

// --- ah_add_free_text_to_shopping_list ---

func registerAddFreeTextToShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_add_free_text_to_shopping_list",
		addingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Add Free-Text to Shopping List"),
		mcp.WithDescription(
			"Add a free-text item to the Albert Heijn shopping list (no product ID needed). "+
				"Use for reminders like 'verse bloemen', 'any good wine', or items not found in search.",
		),
		mcp.WithString("name",
			mcp.Required(),
			mcp.Description("Free-text item description, e.g. 'verse bloemen', 'goede rode wijn'"),
		),
		mcp.WithInteger("quantity",
			mcp.Description("Quantity (default 1)"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		name := req.GetString("name", "")
		if name == "" {
			return errResult("name is required"), nil
		}
		quantity := req.GetInt("quantity", 1)
		if quantity < 1 {
			quantity = 1
		}

		if err := orderModeError(c.AddFreeTextToShoppingList(ctx, name, quantity)); err != nil {
			return errResult(fmt.Sprintf("Failed to add free-text item: %v", err)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Added '%s' (x%d) to shopping list.", name, quantity)), nil
	})
}

// --- ah_remove_from_shopping_list ---

func registerRemoveFromShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_remove_from_shopping_list",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Remove from Shopping List"),
		mcp.WithDescription(
			"Remove one or more items from the Albert Heijn Boodschappenlijst. "+
				"For product items pass product_ids; for free-text items pass names. "+
				"Get product_ids from ah_get_shopping_list.",
		),
		mcp.WithArray("product_ids",
			mcp.WithIntegerItems(),
			mcp.Description("JSON array of product IDs to remove, e.g. [123456, 789012]. Use for product items."),
		),
		mcp.WithArray("names",
			mcp.WithStringItems(),
			mcp.Description(`JSON array of free-text item names to remove, e.g. ["verse bloemen"]. Use for items without a product ID.`),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		productIDs, names, err := listSelectors(req)
		if err != nil {
			return errResult(err.Error()), nil
		}
		if len(productIDs) == 0 && len(names) == 0 {
			return errResult("provide at least one product_id or name to remove"), nil
		}

		items, err := getMainShoppingList(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to read shopping list: %v", err)), nil
		}
		selected, missing := selectListItems(items, productIDs, names, false)
		if len(selected) == 0 {
			return errResult(fmt.Sprintf("no matching items found on the shopping list: %s", strings.Join(missing, ", "))), nil
		}
		removeItems := make([]listPatchItem, 0, len(selected))
		for _, it := range selected {
			removeItems = append(removeItems, it.patch(0, false))
		}
		if err := patchMainShoppingList(ctx, c, removeItems); err != nil {
			return errResult(fmt.Sprintf("Failed to update shopping list: %v", err)), nil
		}
		return mcp.NewToolResultText(withMissing("Removed from shopping list: "+listTitles(selected), missing)), nil
	})
}

// --- ah_check_shopping_list_items ---

func registerCheckShoppingListItems(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_check_shopping_list_items",
		switchingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Tick Off Shopping List Items"),
		mcp.WithDescription(
			"Tick items of the Albert Heijn Boodschappenlijst off, or back on with checked=false. "+
				"They stay on the list. "+
				"For product items pass product_ids; for free-text items pass names. "+
				"Get both from ah_get_shopping_list.",
		),
		mcp.WithArray("product_ids",
			mcp.WithIntegerItems(),
			mcp.Description("Product IDs of the items, e.g. [123456, 789012]."),
		),
		mcp.WithArray("names",
			mcp.WithStringItems(),
			mcp.Description(`Names of free-text items, e.g. ["verse bloemen"].`),
		),
		mcp.WithBoolean("checked",
			mcp.DefaultBool(true),
			mcp.Description("true ticks the items off (default), false puts them back."),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		productIDs, names, err := listSelectors(req)
		if err != nil {
			return errResult(err.Error()), nil
		}
		if len(productIDs) == 0 && len(names) == 0 {
			return errResult("provide at least one product_id or name"), nil
		}
		checked := req.GetBool("checked", true)
		done, already := "Ticked off", "Already ticked off"
		if !checked {
			done, already = "Put back on the list", "Already on the list"
		}

		items, err := getMainShoppingList(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to read shopping list: %v", err)), nil
		}
		selected, missing := selectListItems(items, productIDs, names, true)
		if len(selected) == 0 {
			return errResult(fmt.Sprintf("no matching items found on the shopping list: %s", strings.Join(missing, ", "))), nil
		}

		var changed, unchanged []mainListItem
		var patches []listPatchItem
		for _, it := range selected {
			if it.StrikedThrough == checked {
				unchanged = append(unchanged, it)
				continue
			}
			changed = append(changed, it)
			patches = append(patches, it.patch(it.Quantity, checked))
		}

		var results []string
		if len(changed) > 0 {
			if err := patchMainShoppingList(ctx, c, patches); err != nil {
				return errResult(fmt.Sprintf("Failed to update shopping list: %v", err)), nil
			}
			results = append(results, done+": "+listTitles(changed))
		}
		if len(unchanged) > 0 {
			results = append(results, already+": "+listTitles(unchanged))
		}
		return mcp.NewToolResultText(withMissing(strings.Join(results, ". "), missing)), nil
	})
}

// --- ah_clear_shopping_list ---

func registerClearShoppingList(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_clear_shopping_list",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Clear Shopping List"),
		mcp.WithDescription(
			"Remove ALL items from the Albert Heijn shopping list. "+
				"Irreversible — requires confirm=\"yes\".",
		),
		mcp.WithString("confirm",
			mcp.Enum("yes"),
			mcp.Required(),
			mcp.Description("Must be \"yes\" to confirm clearing the list"),
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		if req.GetString("confirm", "") != "yes" {
			return errResult("confirm must be \"yes\" to clear the shopping list"), nil
		}

		// Read all v2 items, then PATCH each with quantity=0 to remove them.
		items, err := getMainShoppingList(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to read shopping list: %v", err)), nil
		}
		if len(items) == 0 {
			return mcp.NewToolResultText("Shopping list is already empty."), nil
		}
		zeros := make([]listPatchItem, 0, len(items))
		for _, it := range items {
			zeros = append(zeros, it.patch(0, false))
		}
		if err := patchMainShoppingList(ctx, c, zeros); err != nil {
			return errResult(fmt.Sprintf("Failed to clear shopping list: %v", err)), nil
		}
		return mcp.NewToolResultText("Shopping list cleared."), nil
	})
}

// --- ah_shopping_list_to_order ---

func registerShoppingListToOrder(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_shopping_list_to_order",
		changingTool,
		mcp.WithTitleAnnotation("Albert Heijn: Move List to Cart"),
		mcp.WithDescription(
			"Add all unchecked product items from the Albert Heijn shopping list to the online order (cart). "+
				"Free-text items and already-checked items are skipped. "+
				"Use ah_get_cart to review the result.",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		items, err := getMainShoppingList(ctx, c)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to read shopping list: %v", err)), nil
		}
		var orderItems []appie.OrderItem
		for _, it := range items {
			if pid := it.ProductDetails.Product.WebshopID; pid > 0 && !it.StrikedThrough {
				orderItems = append(orderItems, appie.OrderItem{ProductID: pid, Quantity: it.Quantity})
			}
		}
		if len(orderItems) == 0 {
			return errResult("no unchecked products on the shopping list"), nil
		}
		// GetOrder must be called first to cache the active order ID for the header.
		if _, err := c.GetOrder(ctx); err != nil {
			return errResult(fmt.Sprintf("Failed to get active order: %v", err)), nil
		}
		if err := c.AddToOrder(ctx, orderItems); err != nil {
			return errResult(fmt.Sprintf("Failed to move shopping list to order: %v", err)), nil
		}
		return mcp.NewToolResultText("Shopping list items added to your online order. Use ah_get_cart to review."), nil
	})
}
