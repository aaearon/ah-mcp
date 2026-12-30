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
| `AH_ACCOUNT_EMAIL` | *(unset)* | Allow only the AH account with this email address to log in. Recommended for every public server: without it, anyone who knows the address can replace your login with theirs. |
| `AH_LOG_FILE` | *(unset)* | Also write the log, which goes to stderr, to this file. |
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
   AH_MCP_BASE_URL=https://ah-mcp.example.com AH_ACCOUNT_EMAIL=you@example.com ./ah-mcp --transport streamable-http --remote
   ```
2. Add `https://ah-mcp.example.com/mcp` as a custom connector, without a token, and choose Connect.
3. Log in with your password (passkeys are tied to AH's own domain).

How it works: AH only sends login codes to its own app, so it cannot be the login server for Claude. This server is the OAuth server instead, and passes AH's login page through to catch the code. Your password goes through your server but is not stored or logged. The login page answers only the browser that started the login, and only while it is in progress.

Allowed clients: Claude, ChatGPT, Grok, and programs on the computer you log in from, such as Claude Code. Others need a line in `callbacks` in `oauth/oauth.go`. Connections are kept in `oauth.json` next to `tokens.json`, and end after 90 days without use. If the AH login ends, the client asks you to connect again.

The server uses one AH account at a time. Set `AH_ACCOUNT_EMAIL` to the email address of your AH account to tie the server to it: any other account is refused at login, and your own login stays. Without it, the last account that logged in counts, so anyone who knows the address can replace your login. They still do not get to see your account, because a connection works only while the account it was made with is logged in.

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

### Overview

| Tool | Description |
|---|---|
| `ah_get_overview` | Whether anything needs you, in one call: order deadlines, unconfirmed changes, Bonus Box activations, offers on what you usually buy, your list, and the next bonus week. For a morning brief or an assistant that checks regularly. |

### Products and offers

| Tool | Description |
|---|---|
| `ah_search_products` | Search up to 10 keywords at once; Dutch terms work best. `bonus=true` for products on bonus only. |
| `ah_get_products` | Details of up to 20 products by ID, with an image URL. `include_nutritional_info=true` adds calories, fat, protein, etc. |
| `ah_get_previously_bought` | Everything you bought before, online and in store. Optional `query`. |
| `ah_get_frequent_items` | What you buy most, counted over online orders and store receipts of the last months, and how often. `due_only=true` for what is probably running out. |
| `ah_get_bonus_offers` | Bonus offers of this week, or `week=next`. `previously_bought=true` for what you bought before, `spotlight=true` for AH's featured offers. |
| `ah_get_bonus_group_products` | All products in a group deal such as "2+1 gratis", by the `bonus_segment_id` of an offer. |
| `ah_get_bonus_box` | Your personal Bonus Box, and how many offers you can still activate. |
| `ah_activate_bonus_box_offers` | Activate Bonus Box offers. Limited per week and cannot be undone. Requires `confirm=yes`. |
| `ah_search_stores` | Stores near a postal code, or near your own address. |
| `ah_get_last_chance_items` | Vandaag-af / clearance items of a store. |

### Recipes

| Tool | Description |
|---|---|
| `ah_search_recipes` | Search Allerhande recipes by dish or ingredient. |
| `ah_get_recipe` | Ingredients, steps, times and nutrition. `servings` scales the ingredients. |
| `ah_add_recipe_to_shopping_list` | Put everything a recipe needs on the shopping list. `skip` what you have; `dry_run=true` only shows the choice. |

### Shopping list

| Tool | Description |
|---|---|
| `ah_get_shopping_list` | Your shopping list (boodschappenlijst), with prices, offers and an estimated total. |
| `ah_add_to_shopping_list` | Add products to what is already on the list. |
| `ah_add_free_text_to_shopping_list` | Add an item without a product, like "verse bloemen". |
| `ah_check_shopping_list_items` | Tick items off, or back on with `checked=false`. |
| `ah_remove_from_shopping_list` | Remove products or free-text items. |
| `ah_clear_shopping_list` | Remove everything. Requires `confirm=yes`. |
| `ah_shopping_list_to_order` | Put the unticked products of the list in the cart. Replaces the quantity of products that are already in it. |

### Favourite lists

| Tool | Description |
|---|---|
| `ah_get_favorite_lists` | Your favourite lists (lijstjes) with their IDs. |
| `ah_get_favorite_list_items` | The products on one list. |
| `ah_add_to_favorite_list` | Add products to a list. |
| `ah_remove_from_favorite_list` | Remove products from a list. |
| `ah_clear_favorite_list` | Remove everything from a list. Requires `confirm=yes`. |
| `ah_favorite_list_to_order` | Put the products of a list in the cart. Replaces the quantity of products already in it. |

### Cart and orders

| Tool | Description |
|---|---|
| `ah_get_cart` | The active online order: products, total and discount. |
| `ah_update_cart_items` | Set the quantity of products; 0 removes one. Checks that AH applied it. |
| `ah_clear_cart` | Remove everything from the cart. Requires `confirm=yes`. |
| `ah_get_delivery_slots` | Available delivery slots and prices for your own address. View only. |
| `ah_get_orders` | Upcoming orders with the deadline for changes, or past ones with `past=true`. |
| `ah_get_order_details` | The products of one order. Past orders include delivered quantities and the invoice ID. |
| `ah_reopen_order` | Unlock an order for changes. They count only after you confirm the order in the AH app. |
| `ah_revert_order` | Discard the changes to a reopened order. **Does not save them.** |

### Receipts, account and server

| Tool | Description |
|---|---|
| `ah_get_receipts` | In-store receipts (kassabonnen). |
| `ah_get_receipt_details` | Products, discounts and payment of one receipt. |
| `ah_get_member_profile` | Your name, email, and bonus card number (last 4 digits). |
| `ah_get_server_info` | Versions of the server and its AH library. |

## Events

The server implements the [MCP Events extension](https://modelcontextprotocol.io/extensions/events/overview) (`io.modelcontextprotocol/events`, Beta), so a client that supports it can start working when something happens at AH. Other clients see no difference.

| Event | Arguments | Fires when |
|---|---|---|
| `bonus.week_published` | – | The offers and folder of the next bonus week can be seen, usually on Friday |
| `bonus.week_started` | – | A bonus week begins, usually on Monday |
| `bonus_box.published` | – | Your Bonus Box of a new week has offers to choose from |
| `product.bonus_started` | `product_ids` (1–20) | One of the products goes on bonus, or its deal changes |
| `order.closing_soon` | `hours_before` (default 4) | The deadline for changing an order is near |
| `order.status_changed` | `statuses` (optional) | An online order is placed or changes status |
| `delivery_slot.available` | `date`, optional `from` and `to` | A delivery slot on that day frees up |
| `receipt.created` | – | A new in-store receipt is available |

Every event can start work by an agent while you are away. So there are only events that ask for a decision or have a deadline, and not for every change of a price or a list. Orders are checked every few minutes while there is one; the rest when something can have changed, such as the day on which AH shows the next bonus week.

| Delivery | Available on | Notes |
|---|---|---|
| Poll (`events/poll`) | `stdio`, `streamable-http` | |
| Push (`events/stream`) | `stdio`, `streamable-http` | |
| Webhook (`events/subscribe`) | `streamable-http` with OAuth or `AH_MCP_TOKEN` | Public `https` callbacks only. Subscriptions last at most 24 hours unless refreshed, and are kept in `webhooks.json` next to `tokens.json`. That file holds signing secrets (mode `0600`). |

- You must be logged in, as for the tools.
- AH has no event feed: the server compares AH's current state with the state in the client's cursor. If something changes twice between two checks, you get one event.
- Clients that support events are listed in the [client matrix](https://modelcontextprotocol.io/extensions/client-matrix). In Claude Code, start with `CLAUDE_CODE_EXPERIMENTAL_MCP_EVENTS=1 claude` and ask which events it can subscribe to; claude.ai connectors do not support them yet.
- ChatGPT follows an earlier draft of the extension, by webhook only. The server recognizes ChatGPT by its OAuth connection and then speaks that draft, so connect it with OAuth. This is not tested with ChatGPT itself yet.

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
