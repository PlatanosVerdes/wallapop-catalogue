# Operations

## Data

In `WALLA_DATA_DIR`:

| File | Holds |
| :--- | :--- |
| `accounts.json` | Which accounts there are, once one is added or removed in the bot |
| `session.json` | The session |
| `last_run.json` | The last pass |
| `panel.json` | The menu's message id |
| `inbox.json` | What was already told: up to 300 conversations, 60 messages each |
| `let_expire.json` | The listings left to expire (500) |
| `settings.json` | What is off in the account, and whether it is hidden; not there until something is changed |
| `chat.json` | Which conversation each message of the bot is about (500), what the last 100 cards say, the replies written (200), the offers and how answering them went, any deletion not yet reported, and whose damaged settings were told |
| `*.unreadable` | One of the last three files that could not be read |

`session.json`, `last_run.json`, `inbox.json`, `let_expire.json` and `settings.json` are per account;
`accounts.json`, `panel.json` and `chat.json` are at the root. `chat.json` holds names, messages, the text of offers and
replies, so only its owner can read it.

An `inbox.json`, `let_expire.json` or `chat.json` that cannot be read is moved to `*.unreadable`, logged,
and started anew. Without its `chat.json` the bot no longer knows what its older messages are about.
Without `let_expire.json` nothing is renewed for a day; deleting only that file while its `.unreadable`
is there counts as losing it again.

A `settings.json` that cannot be read stays where it is, is logged and told once in the chat. Meanwhile
everything is told and nothing is renewed (`settings_lost` in `last_run`), until a switch is pressed in
Cuentas or the file is mended or deleted. Nothing from before a switch was turned on again is told, by
the clock of the machine less a minute.

Going back to v2026.12.28.6 or older: a hidden account shows and rings again, and is hidden once more with a
newer version.

Going back to v2026.12.28.3 or older: those versions ignore `settings.json`, so they tell and renew
everything.

Going back to v2026.12.28.1 or older: those versions ignore `let_expire.json` and renew everything that
expired, on the first pass. To keep a listing hidden, delete it or stop the passes first.

Going back to v2026.12.28.2 or older: those versions take a paid sale for an offer, and their ❌ Rechazar
cancels it. The offer cards written since then stay in the chat, but their buttons do nothing.

## Accounts

`WALLA_ACCOUNTS=home,work` runs two Wallapop accounts, each with its own session, schedule and
retries. The first keeps its files at the root of the data folder, where a single account has them,
and every other one has a folder with its name. Changing which one is first therefore swaps their
sessions: move the files too. These names are only for the folders and the CLI: the bot, the alerts
and the metrics show the name on the Wallapop profile, read on each pass and when a session is imported.

Accounts are also added and removed in Cuentas. The first time, `accounts.json` is written from
`WALLA_ACCOUNTS`, which no longer counts from then on. If it cannot be read, neither the service nor
the CLI start. An account added gets a folder `acc-` and 8 random characters, never used again. The files
of a removed one go to `removed/<name>` (`removed/no.name` for the account without a name), without its session, which
is deleted. The others stay where they are, also when the first is removed. A change cut short by a stop
is ended or undone at the next start.

To mend an `accounts.json` that cannot be read, or that names no account, stop the service, keep a copy, and
write it by hand with one entry per account folder that has a `session.json`:

```json
{"accounts": [{"name": "home", "root": true}, {"name": "acc-k3j9x2ab"}]}
```

`root` is only for the account with its `session.json` at the root of the data folder. Leave it out when
there is none, and use the name `""` if that account never had a name. The names have to be the same as before,
or the older cards can no longer be answered. Deleting the file instead goes back to `WALLA_ACCOUNTS`,
without the accounts added in the bot, and with those removed there again but without a session.

The CLI works with the same accounts, and `--account` also takes the name on the profile. It cannot add
or remove them.

Going back to a version without `accounts.json`: it only reads `WALLA_ACCOUNTS`, so put there the names
in that file, in its order. The first has to be the one with `"root": true`; if it was removed, put any
new name first, which will be an account without a session. A single account without a name cannot be
listed with others: give it one, and its older messages can no longer be answered. Without that change,
the removed ones come back without a session and the added ones stop.

## CLI

```bash
wallapop-catalogue serve                   # the messages, the daily pass, the bot, /healthz
wallapop-catalogue run                     # a pass now, also with the renewals off
wallapop-catalogue run --dry-run           # what it would reactivate
wallapop-catalogue session show | refresh  # check the session

# with several accounts, import and refresh say which
wallapop-catalogue session import --account work
```

## Configuration

| Variable | Default | |
| :--- | :--- | :--- |
| `WALLA_TELEGRAM_TOKEN` | – | @catapopbot's token (without it and the chat there is no bot, and `/healthz` warns) |
| `WALLA_TELEGRAM_CHAT` | – | Owner's chat, the only one answered. Only one of the two set is an error |
| `WALLA_ACCOUNTS` | – | Names of the accounts, comma separated (empty = a single one). Ignored once there is an `accounts.json` |
| `WALLA_INTERVAL` | `24h` | Time between passes |
| `WALLA_INBOX` | `on` | `off` stops watching the messages; the menu keeps working |
| `WALLA_INBOX_EVERY` | `2m` | Time between reads of each inbox, give or take a fifth (at least `20s`) |
| `WALLA_RETRY_EVERY` | `15m` | Retry after a failed pass, and the longest wait of an inbox that fails |
| `WALLA_MIN_PAUSE` / `MAX_PAUSE` | `20s` / `90s` | Pause between reactivations |
| `WALLA_MAX_PER_RUN` | `25` | Listings touched per pass |
| `WALLA_WARN_BEFORE` | `72h` | `/healthz` warns this long before the cookie expires |
| `WALLA_DATA_DIR` | `./data` | Data folder |
| `WALLA_PORT` | `8000` | `/healthz` port |
| `WALLA_PUSHGATEWAY` | – | Where metrics go |
| `WALLA_LOG_JSON` | – | `1` for JSON logs |

Endpoints can be overridden without a rebuild: `WALLA_TELEGRAM_URL`, `WALLA_BASE_URL`, `WALLA_WEB_URL`,
`WALLA_PATH_ITEMS`, `WALLA_PATH_REACTIVATE`, `WALLA_REACTIVATE_METHOD`, `WALLA_SIGN_SCHEME`,
`WALLA_DEVICE_ID`, `WALLA_APP_VERSION`.

## Health

`/healthz` always answers 200 while the process runs. Each account has a `status`:

- `down` needs somebody to import the session: there is none, it cannot be read, its cookie expired, or
  Wallapop rejected it in the last pass or while reading the inbox.
- `warn` fixes itself, or can wait: the cookie is about to expire, the last pass failed for another
  reason (the network, a 5xx, a 403), or the inbox failed three times in a row.
- `ok` otherwise.

The top `status` is the worst of them, and at least `warn` when there is no bot (`bot_missing`) or
Telegram cannot be read for three minutes (`bot_failing_since`, shown from the first failure). `inbox`
has when it was last read, the failures in a row and why. In `last_run`, `inactive` and `let_go` count
the listings left alone on purpose, which are not failures: with the renewals off, `let_go` has all the
expired ones.

Metrics go to the Pushgateway under the job `wallapop-catalogue`: `wallapop_last_run_status`,
`wallapop_last_run_timestamp`, `wallapop_expired_listings`, `wallapop_reactivated_listings` and
`wallapop_session_days_remaining`, with an `account` label when the accounts are named (the profile name).
`wallapop_last_run_status` is 0 when fine, 1 when a retry may fix it and 2 when the session has to be
imported. A session rejected while reading the inbox brings that account's pass forward, so the 2 is
there in moments and not the next day.

Every 5 minutes the job `wallapop-inbox` gets `wallapop_inbox_last_read_timestamp` (0 until the first
read) and `wallapop_inbox_failures`, the rounds failed in a row. It is a job apart, so it does not touch
the push time of the daily pass.

## Stopping

A stop waits up to 35 s for what is half done: a reply on its way, an answer to an offer, a deletion, a
pass. Compose has to allow more than that (`stop_grace_period: 40s`), or docker kills it after 10 s. What
does not finish is explained after the restart.
