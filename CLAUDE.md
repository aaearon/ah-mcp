# ah-mcp

Go MCP server for the Albert Heijn app API, on top of [appie-go](https://github.com/gwillem/appie-go) and [mcp-go](https://github.com/mark3labs/mcp-go).

```bash
scripts/check.sh   # what CI runs: gofmt, go mod tidy, vet and race tests
```

## Layout

| Path | Contents |
|---|---|
| `main.go` | Flags, environment and transports |
| `auth.go`, `client.go` | AH tokens and the client that uses them: storage, refresh |
| `account.go` | Whose login it is: login, logout, `AH_ACCOUNT_EMAIL` |
| `relay.go`, `login_page.go` | Relays AH's login page to catch the login code; used by `ah_login` and OAuth |
| `httpauth.go` | Guard of the HTTP server without OAuth |
| `oauth/` | This server's own OAuth authorization server, and guard of `/mcp`. Not AH's login. |
| `events/` | MCP Events extension, in front of mcp-go, which does not support it |
| `tools/` | The tools, one file per topic; `tools/events.go` has the event types, `tools/event_checks.go` how they are found |
| `icon/` | Server icon |
| `internal/atomicfile/` | Writing private state files |

## Adding or changing a tool

- Register it with `addTool` in a `Register...` function that `Register` in `tools/tool.go` calls. `addTool` checks the login, refreshes the token and passes the AH client.
- Start the options with `readTool`, `addingTool`, `switchingTool` or `changingTool`. They set the hints that clients use to decide whether to ask the user. `TestToolAnnotations` lists every tool.
- Declare real JSON types (`WithNumber`, `WithBoolean`, `WithArray`, `Enum`), but read them with `req.GetInt`, `req.GetFloat`, `req.GetBool`, `limitArg`, `listArg[T]` and `quantityItems`, because some clients send strings.
- Prefer a parameter on an existing tool to a new tool: overlapping tools make the model choose worse.
- Tools that cannot be undone need `confirm="yes"` and say so.
- An error says what to do next. Never report success that AH did not confirm.
- In output `price` is the regular price and `bonus_price` the discounted one; see `tools/price.go`.
- Return data with `jsonResult`. Never put a member's own data in `GlobalCache`: it is shared between accounts.
- Update the tables in `README.md`; `TestREADME` checks that they list every tool. Add a scenario to `TESTING.md` only for what needs a real account.

## Login state

- Every change of the tokens file holds `refreshMu`: AH may accept a refresh token only once.
- Only `RefreshIfNeeded` refreshes. Call it before using a client; `addTool` does.
- OAuth connections, event cursors and webhooks belong to one AH account. Never let one answer for another.

## Albert Heijn's API

- It is undocumented and changes without notice. GraphQL introspection is off, so check a field against the live API before using it; an anonymous token is enough for most queries, and even has its own shopping list.
- The shopping list `PATCH` sets quantities instead of adding to them, and rejects items without `type` and `originCode`.
- Bonus periods come from AH's metadata and shift around holidays: usually shown on Friday (`nextPeriodVisibleFrom`) and valid from Monday. That day has no hour, and the period can be there before its offers, so check for offers.
- `orderRevert` discards the edits of a reopened order; submitting it again is only possible in the AH app.
- AH's `modifiable` flag stays true after the cut-off; use `IsAfterCutOff`.
- Times are UTC in delivery slots. Show Dutch time.

## Tests

No test calls AH. Use `fakeAH` and `callTool` in `tools/fake_test.go`. Try new calls by hand first, and copy the real response into the test, without names, addresses and card numbers.
