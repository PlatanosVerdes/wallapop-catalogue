<p align="center">
  <img src="assets/icon.jpg" width="96" alt="">
</p>

<h1 align="center">wallapop-catalogue</h1>

<p align="center">
  <a href="https://github.com/PlatanosVerdes/wallapop-catalogue/tags"><img src="https://img.shields.io/github/v/tag/PlatanosVerdes/wallapop-catalogue?label=release&color=2f7d3a" alt="Latest release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/PlatanosVerdes/wallapop-catalogue" alt="Go version">
</p>

Runs my Wallapop accounts from a Telegram bot of its own, [@catapopbot](https://t.me/catapopbot). It
tells every new message, offer and sale, sends the answers I write, and reserves, deletes and
reactivates listings. Once a day it reactivates the expired ones, with a random pause between them.
It never answers anybody by itself.

Runs on the Raspberry from [rpi-services](https://github.com/PlatanosVerdes/rpi-services). Go, no
dependencies, CalVer tag on every push to main. The searches bot for friends is a separate service,
[wallabot](https://github.com/PlatanosVerdes/wallabot).

## Running it

```bash
export WALLA_TELEGRAM_TOKEN=<bot token>
export WALLA_TELEGRAM_CHAT=<owner chat id>
wallapop-catalogue session import --cookie '<value>'   # the browser session, see docs/pass.md
wallapop-catalogue serve                               # the messages, the daily pass, the bot, /healthz
```

In production it is the image `ghcr.io/platanosverdes/wallapop-catalogue`; the compose entry is in
[deploy/docker.md](deploy/docker.md). Commands: `/menu`, `/mensajes`, `/estado` and `/reactivar`. Press
Start on the bot first: until then Telegram takes no notice from it.

| Variable | Default | |
| :--- | :--- | :--- |
| `WALLA_TELEGRAM_TOKEN` | – | @catapopbot's token (empty = no bot) |
| `WALLA_TELEGRAM_CHAT` | – | Owner's chat, the only one answered |
| `WALLA_ACCOUNTS` | – | Names of the accounts, comma separated (empty = a single one) |
| `WALLA_INBOX` | `on` | `off` stops watching the messages |
| `WALLA_INTERVAL` | `24h` | Time between passes |
| `WALLA_DATA_DIR` | `./data` | Data folder |

## Docs

| | |
| :--- | :--- |
| [The bot](docs/bot.md) | Commands, notices, answering, offers and listings |
| [The pass and the session](docs/pass.md) | What a pass calls, and how to import the browser session |
| [Operations](docs/operations.md) | Data files, the CLI, every setting, health and metrics |
| [Deploy](deploy/docker.md) | The compose entry used on the Pi |
