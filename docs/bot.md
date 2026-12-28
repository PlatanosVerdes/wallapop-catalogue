# The services bot

## The services bot

@PlatanosServicesBot is shared by the small services on the Pi, so every command carries the
service's prefix. Only the owner's chat (`WALLA_TELEGRAM_CHAT`) is answered.

| Command | What it does |
| :--- | :--- |
| `/wallapop_menu` | The menu: what each account has, and buttons for the rest |
| `/wallapop_estado` | Per account: last pass, next one, and how long the session can still renew itself |
| `/wallapop_reactivar` | A pass right now; the menu shows the outcome when it ends |

The menu is a single message that changes in place, like wallabot's. A command deletes itself and the
old menu, and shows the menu again at the bottom. An account opens as one button per listing
(🔖 reserved, ⏰ expired), and a listing shows its price and state, a link to it and, when expired, ♻️
to reactivate it alone.

Telegram hands each update to one reader only. With `WALLA_TELEGRAM_UPDATES=push`
[switchboard](https://github.com/PlatanosVerdes/switchboard) is that reader: it posts this service's
updates to `POST /telegram/update` and reads its menu from `GET /telegram/commands`. The default,
`poll`, has this service read the bot itself, which is also the way back if switchboard fails. Any
service can still send to the bot.

Nothing is sent on its own: a dead or expiring session and a pass that stopped running are Grafana
alerts, built on the metrics below.
