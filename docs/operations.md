# Operations

## Data

In `WALLA_DATA_DIR`:

| File | Holds |
| :--- | :--- |
| `session.json` | The session |
| `last_run.json` | The last pass |
| `panel.json` | The menu's message id |
| `inbox.json` | What was already told: up to 300 conversations, 60 messages each |
| `chat.json` | Which conversation each message of the bot is about (500), and the replies written (200) |

`session.json`, `last_run.json` and `inbox.json` are per account; the other two are at the root.
`chat.json` holds names and, until it is sent, the text of a reply, so only its owner can read it.

## Accounts

`WALLA_ACCOUNTS=home,work` runs two Wallapop accounts, each with its own session, schedule and
retries. The first keeps its files at the root of the data folder, where a single account has them,
and every other one has a folder with its name. Changing which one is first therefore swaps their
sessions: move the files too. These names are only for the folders and the CLI: the bot, the alerts
and the metrics show the name on the Wallapop profile, read at each renewal.

## CLI

```bash
wallapop-catalogue serve                   # the messages, the daily pass, the bot, /healthz
wallapop-catalogue run --dry-run           # what a pass would reactivate
wallapop-catalogue session show | refresh  # check the session

# with several accounts, import and refresh say which
wallapop-catalogue session import --account work
```

## Configuration

| Variable | Default | |
| :--- | :--- | :--- |
| `WALLA_TELEGRAM_TOKEN` | – | @catapopbot's token (empty = no bot) |
| `WALLA_TELEGRAM_CHAT` | – | Owner's chat, the only one answered |
| `WALLA_ACCOUNTS` | – | Names of the accounts, comma separated (empty = a single one) |
| `WALLA_INTERVAL` | `24h` | Time between passes |
| `WALLA_INBOX` | `on` | `off` stops watching the messages; the menu keeps working |
| `WALLA_INBOX_EVERY` | `1m` | Time between reads of each inbox, give or take a fifth (at least `20s`) |
| `WALLA_RETRY_EVERY` | `15m` | Retry after a failed pass, and the longest wait of an inbox that fails |
| `WALLA_TELEGRAM_UPDATES` | `poll` | `push` takes the bot's updates on `POST /telegram/update` instead |
| `WALLA_MIN_PAUSE` / `MAX_PAUSE` | `20s` / `90s` | Pause between reactivations |
| `WALLA_MAX_PER_RUN` | `25` | Listings touched per pass |
| `WALLA_WARN_BEFORE` | `72h` | `/healthz` warns this long before the cookie expires |
| `WALLA_DATA_DIR` | `./data` | Data folder |
| `WALLA_PORT` | `8000` | `/healthz` port |
| `WALLA_PUSHGATEWAY` | – | Where metrics go |
| `WALLA_LOG_JSON` | – | `1` for JSON logs |

Endpoints can be overridden without a rebuild: `WALLA_BASE_URL`, `WALLA_WEB_URL`,
`WALLA_PATH_ITEMS`, `WALLA_PATH_REACTIVATE`, `WALLA_REACTIVATE_METHOD`, `WALLA_SIGN_SCHEME`,
`WALLA_DEVICE_ID`, `WALLA_APP_VERSION`.

## Health

`/healthz` always answers 200 while the process runs. Each account's `status` is `down` without a
valid session, `warn` when the cookie is about to expire, the last pass failed or the inbox failed
three times in a row, `ok` otherwise; the top one is the worst of them. `inbox` has when it was last
read, the failures in a row and why.

Metrics go to the Pushgateway under the job `wallapop-catalogue`: `wallapop_last_run_status`,
`wallapop_last_run_timestamp`, `wallapop_expired_listings`, `wallapop_reactivated_listings` and
`wallapop_session_days_remaining`, with an `account` label when the accounts are named (the profile name).

Every 5 minutes the job `wallapop-inbox` gets `wallapop_inbox_last_read_timestamp` (0 until the first
read) and `wallapop_inbox_failures`, the rounds failed in a row. It is a job apart, so it does not touch
the push time of the daily pass.
