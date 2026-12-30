# ah-mcp — Albert Heijn MCP Server

[![License: AGPL-3.0](https://img.shields.io/badge/License-AGPL--3.0-blue.svg)](LICENSE)

A [Model Context Protocol](https://modelcontextprotocol.io) server for the Albert Heijn (🇳🇱) supermarket API. Works with any MCP-compatible client.

## What you can do

Things the AH app and website can't do — but your AI assistant can:

**Smart shopping**
> *"Check my shopping list and add everything that's currently on bonus to my cart"*

> *"I want to make spaghetti bolognese for 4 people — find the ingredients at AH and add them to my list"*

> *"Find me a healthy snack that's on bonus and costs less than €2"*

**Know your habits**
> *"What do I order most often? Show me the top 10 and check which ones are on bonus this week"*

> *"What did I spend on groceries last month based on my kassabonnen?"*

> *"I usually buy melk, kaas, and brood — am I missing any of them in my current cart?"*

**Last-minute deals**
> *"What vandaag-af items are available near postal code 1234AB? Anything worth getting?"*

> *"Are there any bonus deals on dairy products this week?"*

**Cart management**
> *"Clear my cart and rebuild it from my shopping list"*

> *"I'm over budget — which items in my cart are not on bonus and could be swapped for cheaper alternatives?"*

---

## What this is

**ah-mcp** exposes the Albert Heijn mobile API as MCP tools so your AI assistant can:

- Search products, check bonus offers, and drill into promotion groups
- Browse last-chance / vandaag-af clearance items (store-specific)
- Manage your online shopping cart (view, add, update, remove, clear)
- View order history, order details, and frequently bought items
- Read and update your shopping list and named favourite lists
- Move your shopping list directly to your online order
- View in-store receipts (kassabonnen) with full item details
- Fetch your member profile and find nearby stores

Authentication is handled entirely through a reverse-proxy OAuth flow — no tokens are ever stored in the project directory.

## Compatibility

| Client | Transport | Status |
|---|---|---|
| Claude Desktop | stdio | ✅ tested |
| Claude Desktop | Streamable HTTP | ✅ tested |
| Claude.ai (web) | Streamable HTTP | ✅ tested |

Supports MCP protocol versions up to `2026-07-28`, and [MCP Events](#events) on `stdio` and `streamable-http`.

## Quick start (pre-built binary)

1. Download the latest binary from Releases.
2. Run it:
   ```bash
   ./ah-mcp --transport stdio              # local client — browser opens automatically on login
   ./ah-mcp --transport sse                # local SSE — browser opens automatically on login
   ./ah-mcp --transport sse --remote       # remote SSE server — login returns a URL instead
   ./ah-mcp --transport streamable-http    # remote Streamable HTTP — more stable through proxies
   ```
3. Ask your AI assistant to call **`ah_login`**. In local mode the browser opens automatically; in remote mode the assistant returns a URL for you to open.

## Build from source

```bash
git clone https://github.com/aaearon/ah-mcp
cd ah-mcp
go build -o ah-mcp .
```

Requires Go 1.27.5+ (an older Go toolchain downloads it automatically).

## Environment variables

| Variable | Default | Description |
|---|---|---|
| `AH_CALLBACK_HOST` | `http://localhost:9876` | Not used with [OAuth](#connect-with-oauth), where the login page is on `AH_MCP_BASE_URL`. Base URL for the OAuth proxy. Users open this URL in their browser during login. Override to your server's public URL for remote deployments. |
| `AH_CALLBACK_PORT` | `9876` | Port the temporary OAuth reverse-proxy server listens on. |
| `AH_MCP_PORT` | `3000` | Port for the MCP HTTP server (`--transport sse` or `--transport streamable-http`). |
| `AH_MCP_BASE_URL` | `http://localhost:3000` | Public base URL advertised to MCP clients. **Must be set for remote deployments** — otherwise clients receive a `localhost` URL they cannot reach. Example: `https://myserver.example.com` |
| `AH_TOKENS_PATH` | `~/.config/ah-mcp/tokens.json` | Override the XDG token storage path. Directory is created automatically (mode `0700`). File is written with mode `0600`. |
| `AH_REMOTE` | `false` | Set to `true` to enable remote mode (same as `--remote` flag). Disables automatic browser opening on login. |
| `AH_MCP_TOKEN` | *(unset)* | Secret token required to access the HTTP server (`sse` and `streamable-http`), and to offer [events](#events) by webhook. When set, all requests must supply it via `Authorization: Bearer <token>` header or `?token=<token>` query parameter. Optional on a public `streamable-http` server, where clients can [connect with OAuth](#connect-with-oauth); strongly recommended for a public `sse` server. |

Copy `.env.example` to `.env` and uncomment lines you want to change.

## Token storage

Tokens are stored in the XDG-compliant config directory:

| Platform | Default path |
|---|---|
| Linux | `~/.config/ah-mcp/tokens.json` |
| macOS | `~/Library/Application Support/ah-mcp/tokens.json` |
| Windows | `%AppData%\ah-mcp\tokens.json` |

The directory is created with mode `0700` and the file with mode `0600` (owner read/write only). Tokens are refreshed automatically before every API call — you only need to run `ah_login` once.

Override with `AH_TOKENS_PATH` if needed.

## First login

Just call the **`ah_login`** tool from your AI assistant.

**Local mode** (default — browser opens and the call blocks until login completes):
```
User: log in to ah
Assistant: calls ah_login  ← browser opens automatically
→ (you complete login in browser)
→ "Login successful! Connected as Jan Jansen."  ← single call, no confirmation needed
```

**Remote mode** (`--remote` flag or `AH_REMOTE=true` — URL returned for manual opening):
```
User: log in to ah
Assistant: calls ah_login
→ "Please open this URL in your browser to log in to Albert Heijn:
   https://ah-mcp.example.com/login?..."
→ (complete login in browser)
→ (call ah_login again)
→ "Login successful! Connected as Jan Jansen."
```

No configuration needed for local use.

## Client setup guides

### Connect with OAuth

If `AH_MCP_BASE_URL` starts with `https://`, the `streamable-http` server has OAuth: clients show their own **Connect** button and you log in to Albert Heijn right there; there is no token to copy and no need for `ah_login`.

1. Start the server with its public address, and let your reverse proxy send that host to `AH_MCP_PORT`:
   ```bash
   AH_MCP_BASE_URL=https://ah-mcp.example.com ./ah-mcp --transport streamable-http --remote
   ```
2. Add `https://ah-mcp.example.com/mcp` as a custom connector, without a token, and choose Connect.
3. Log in with your password (passkeys are tied to AH's own domain).

How it works: AH only sends login codes to its own app, so it cannot be the login server for Claude. This server is the OAuth server instead, and passes AH's login page through to catch the code. Your password goes through your server but is not stored or logged. The login page answers only the browser that started the login, and only while it is in progress.

Allowed clients: Claude, ChatGPT, Grok, and programs on the computer you log in from, such as Claude Code. Others need a line in `callbacks` in `oauth/oauth.go`. Connections are kept in `oauth.json` next to `tokens.json`, and end after 90 days without use. If the AH login ends, the client asks you to connect again.

The server uses one AH account at a time: the last one that logged in. Anyone who knows the address and has an AH account can connect, which replaces your login. They do not get to see your account, because a connection works only while the account it was made with is logged in; yours works again after you reconnect.

### Claude.ai (web) / Claude Desktop — Streamable HTTP with a fixed token

Streamable HTTP uses regular HTTP requests instead of a persistent SSE connection — more stable through proxies and cloud infrastructure.

1. Start the server with `--remote` on your remote machine:
   ```bash
   ./ah-mcp --transport streamable-http --remote
   ```
2. Open Claude → Settings → Connections → Add custom MCP server.
3. Paste the URL `https://your-server/mcp` and add a request header `Authorization` with the value `Bearer your-secret-token`. (`?token=your-secret-token` in the URL also works, but URLs end up in logs.)

### Claude.ai (web) — SSE (legacy)

1. Start the server: `./ah-mcp --transport sse` (exposes port 3000).
2. Open Claude.ai → Settings → Connections → Add MCP server.
3. Paste the SSE URL: `http://your-server:3000/sse`

### Claude Desktop — SSE or stdio

**SSE** (remote server — run with `--remote` on the server side):

```json
{
  "mcpServers": {
    "ah": {
      "url": "http://your-server:3000/sse"
    }
  }
}
```

**stdio** (local binary):

```json
{
  "mcpServers": {
    "ah": {
      "command": "/path/to/ah-mcp",
      "args": ["--transport", "stdio"]
    }
  }
}
```

### Windsurf / Cursor — stdio

Add to your MCP config (usually `~/.codeium/windsurf/mcp_config.json` or `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "ah": {
      "command": "/path/to/ah-mcp",
      "args": ["--transport", "stdio"]
    }
  }
}
```

## Remote server deployment

### systemd setup

1. Create a dedicated user:
   ```bash
   sudo useradd -r -m -d /home/ah-mcp -s /sbin/nologin ah-mcp
   ```
2. Copy the binary:
   ```bash
   sudo cp ah-mcp /usr/local/bin/ah-mcp
   sudo chmod 755 /usr/local/bin/ah-mcp
   ```
3. Create `/home/ah-mcp/.env`:
   ```env
   AH_MCP_BASE_URL=https://ah-mcp.example.com
   AH_MCP_PORT=3000
   AH_REMOTE=true
   AH_MCP_TOKEN=your-secret-token-here
   ```
4. Install and start the service:
   ```bash
   sudo cp ah-mcp.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now ah-mcp
   ```
5. Put a reverse proxy (nginx, Caddy) in front to handle TLS.

Tokens are stored automatically at `/home/ah-mcp/.config/ah-mcp/tokens.json` — no `AH_TOKENS_PATH` override needed.

## Available tools

### Authentication

| Tool | Description |
|---|---|
| `ah_login` | Log in via browser OAuth. First call returns a URL; call again after completing login. |
| `ah_logout` | Delete stored tokens to log out or switch accounts. |

### Products

| Tool | Description |
|---|---|
| `ah_search_products` | Search products by keyword (Dutch terms preferred). |
| `ah_search_products_filtered` | Search with optional `bonus=true` filter for on-sale items only. |
| `ah_get_product` | Full detail for one product by ID. Add `include_nutritional_info=true` for calories, fat, protein, etc. |
| `ah_get_bonus_offers` | Bonus/promotional offers. Optional `week='next'` to preview next week. Optional keyword filter. |
| `ah_get_spotlight_bonus_products` | Curated featured/spotlight bonus subset. Optional `limit`. |
| `ah_get_bonus_box` | Personalized weekly Bonus Box offers. Optional `date` (empty, `next`, or any `YYYY-MM-DD` in the week). |
| `ah_activate_bonus_box_offers` | Activate Bonus Box offers by ID. Limited per week and cannot be undone. Requires `confirm=yes`. |
| `ah_get_bonus_group_products` | All products in a specific bonus deal group (e.g. "2+1 gratis"). Use `segment_id` from `ah_get_bonus_offers`, and `week='next'` for next week's offers. |
| `ah_get_last_chance_items` | Vandaag-af / clearance items from a specific store. |
| `ah_search_stores` | Find AH stores near a postal code (or your registered address). |
| `ah_get_previously_bought` | Everything you bought before, online and in store. Optional `query`, `limit`, `page`. |

### Recipes

| Tool | Description |
|---|---|
| `ah_search_recipes` | Search Allerhande recipes by dish or ingredient. |
| `ah_get_recipe` | Ingredients, steps, times and nutrition of one recipe. |

### Shopping cart (online order)

| Tool | Description |
|---|---|
| `ah_get_cart` | View current online cart: items, quantities, total price. |
| `ah_get_cart_summary` | Cart totals only: item count, price, discount, delivery cost. |
| `ah_update_cart_item` | Set quantity for a product in the cart (0 removes it). |
| `ah_remove_from_cart` | Remove a single product from the cart. |
| `ah_clear_cart` | Remove all items from the cart. Requires `confirm=yes`. |

### Order history & editing

| Tool | Description |
|---|---|
| `ah_get_fulfillments` | All open order fulfillments with full delivery slot, address, and status (unfiltered). |
| `ah_get_delivery_slots` | Available delivery slots and their prices for your own address. Optional `date`. View only. |
| `ah_get_order_history` | Upcoming delivery orders with status, modifiable flag and the deadline for changes. |
| `ah_get_past_orders` | Past/delivered orders. |
| `ah_get_order_details` | Full item list for a specific past or upcoming order. Past orders include delivered quantities and the invoice ID. |
| `ah_get_frequent_items` | Products you order most often, from open orders and the last 50 past orders. |
| `ah_reopen_order` | Unlock a submitted order for editing (before closing time). Edits count only after the user confirms the order in the AH app. |
| `ah_update_order_items` | Add/change/remove items in a reopened order. Reads the order back, because AH can accept a change without applying it. |
| `ah_revert_order` | Discard edits to a reopened order and restore the previously submitted version. **Does not save changes.** |

### Shopping list

| Tool | Description |
|---|---|
| `ah_get_shopping_list` | View your shopping list with item names and IDs. |
| `ah_add_to_shopping_list` | Add products by ID and quantity. |
| `ah_add_free_text_to_shopping_list` | Add a free-text reminder (no product ID needed). |
| `ah_remove_from_shopping_list` | Remove items by product ID or free-text name. |
| `ah_clear_shopping_list` | Remove all items from the list. Requires `confirm=yes`. |
| `ah_shopping_list_to_order` | Move all unchecked product items from your list to the cart. |
| `ah_get_favorite_lists` | List all named favourite lists with IDs. |
| `ah_get_shopping_list_items` | Items inside a specific favourite list. Use `list_id` from `ah_get_favorite_lists`. |
| `ah_add_to_favorite_list` | Add products to a named favourite list. |
| `ah_remove_from_favorite_list` | Remove products from a named favourite list. |
| `ah_favorite_list_to_order` | Add all products of a favourite list to the cart. Replaces the quantity of products already in it. |
| `ah_clear_favorite_list` | Remove all items from a favourite list. Requires `confirm=yes`. |

### Receipts

| Tool | Description |
|---|---|
| `ah_get_receipts` | List recent in-store receipts (kassabonnen) with dates and totals. |
| `ah_get_receipt_details` | Full item breakdown with product IDs, discounts, and payment method for one receipt. |

### Member

| Tool | Description |
|---|---|
| `ah_get_member_profile` | Your name, email, and bonus card number. |

## Events

The server implements the [MCP Events extension](https://modelcontextprotocol.io/extensions/events/overview) (`io.modelcontextprotocol/events`, Beta), so a client that supports it can start working when something happens at AH. Other clients see no difference.

| Event | Arguments | Fires when | Checked every |
|---|---|---|---|
| `bonus.week_published` | – | The offers of a new bonus week are published | 30 min |
| `product.bonus_started` | `product_ids` (1–20) | One of the products goes on bonus, or its deal changes | 15 min |
| `order.status_changed` | – | An online order is placed or changes status | 5 min |
| `receipt.created` | – | A new in-store receipt is available | 10 min |

| Delivery | Available on | Notes |
|---|---|---|
| Poll (`events/poll`) | `stdio`, `streamable-http` | |
| Push (`events/stream`) | `stdio`, `streamable-http` | |
| Webhook (`events/subscribe`) | `streamable-http` with OAuth or `AH_MCP_TOKEN` | Public `https` callbacks only. Subscriptions last at most an hour unless refreshed, and are kept in memory. |

- You must be logged in, as for the tools.
- AH has no event feed: the server compares AH's current state with the state in the client's cursor. If something changes twice between two checks, you get one event.
- Clients that support events are listed in the [client matrix](https://modelcontextprotocol.io/extensions/client-matrix). In Claude Code, start with `CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1 claude` and ask which events it can subscribe to; claude.ai connectors do not support them yet.
- ChatGPT follows an earlier draft of the extension (another capability field and error codes), so it does not find these events yet.

## Troubleshooting

**403 "unexpected Host header"**
Without OAuth and `AH_MCP_TOKEN`, `streamable-http` accepts requests over loopback only for `localhost` and the host in `AH_MCP_BASE_URL`, to keep websites from reaching it through your browser. If a reverse proxy runs on the same machine, set `AH_MCP_BASE_URL` to the public URL, or set a token.

**Port conflict on 9876 or 3000**
Change via `AH_CALLBACK_PORT` or `AH_MCP_PORT` in your `.env`.

**Login timeout after 10 minutes**
The login timed out. Call `ah_login` again and complete the browser flow faster.

**Token issues / expired session**
Call `ah_logout` then `ah_login`. Or delete `tokens.json` manually:
- Linux: `rm ~/.config/ah-mcp/tokens.json`
- macOS: `rm ~/Library/Application\ Support/ah-mcp/tokens.json`
- Windows: `del %AppData%\ah-mcp\tokens.json`

**Last-chance items require a store**
`ah_get_last_chance_items` needs a store ID or postal code — bargain items are store-specific. Provide `store_id` or `postal_code` as a parameter.

**"Not logged in" error**
Run `ah_login` first. In local mode the browser opens automatically; in remote mode (`--remote` / `AH_REMOTE=true`) open the URL the assistant returns.

## Acknowledgements

**ah-mcp** is built on top of [**appie-go**](https://github.com/gwillem/appie-go) — a Go client library for the Albert Heijn mobile API by [@gwillem](https://github.com/gwillem). It provides the authenticated HTTP client, all API call implementations (product search, bonus offers, orders, shopping lists, member profile, bargain items), and the OAuth token format. This project uses it as a library dependency without modification.

The reverse-proxy login flow in `relay.go` is inspired by the approach in appie-go's `login.go`, adapted to return a URL string rather than open a browser — making it safe for server-side MCP use.
