# The bot

[@catapopbot](https://t.me/catapopbot) belongs to this service alone and answers only the owner's chat
(`WALLA_TELEGRAM_CHAT`); anybody else gets silence. Press Start on it once: Telegram refuses the notices
of a bot nobody started. They wait, and go out right after.

| Command | What it does |
| :--- | :--- |
| `/menu`, `/start` | The menu: what each account has, and buttons for the rest |
| `/mensajes` | The latest conversations of each account |
| `/estado` | Per account: last pass, next one, and how long the session can still renew itself |
| `/reactivar` | A pass right now; the menu shows the outcome when it ends |

The menu is a single message that changes in place, like wallabot's. A command deletes itself and the
old menu, and shows the menu again at the bottom.

## Messages

Each account's inbox is read about once a minute. The first read of an account only notes where it is:
the old conversations are not told. After that every message somebody else writes is told once, whether it was
already read in the app or not. Several in a row from one person come in one notice.

A message counts as told only when Telegram takes it. If Telegram or Wallapop fail, the next rounds try
again, waiting longer each time, up to `WALLA_RETRY_EVERY`. If the service stops in the instant between
sending a notice and noting it, that notice comes twice.

With `WALLA_INBOX=off` nothing is watched. When it is turned on again, what came in between is told;
delete the account's `inbox.json` first to start from now.

## Answering

Reply to a notice, or press ✏️ Responder. The text goes to that person, from the account they wrote to.
Text that is not a reply goes to nobody, and the bot says so. Only text can be sent.

- Sent: ✅, hanging from what you wrote.
- Not sent: ⚠️ with the reason and 🔁 to send the same text.
- Nobody knows, because the connection was cut halfway: ❓, and it has to be checked in Wallapop. There
  is no button, because it could send it twice.
- Written while the service was down: sent if it is less than 10 minutes old. If it is older, or the
  service stopped before sending it, the bot asks first.

The same Telegram message is never sent twice, even across restarts. The bot remembers its last 500
messages; to answer an older one, open the conversation from the menu.

## Offers and sales

An offer has its amount and the buttons it allows. Each asks for a second yes, and the offer is read again
before each step: if it changed or is no longer pending, nothing is done. An offer that Wallapop only
lets accept in the app says why and has no ✅ button.

A sale is told once per conversation. Wallapop writes those texts on its servers and its web app does
not have them, so they are recognised by their words ("has vendido", "ha comprado", "ha pagado"...). If
none matches, the first delivery notice of the conversation is told as 📦, so an unknown wording is
not missed. Later delivery steps, cancellations and the delivery notices of what the owner buys are not
told.

## Listings

An account opens as one button per listing (🔖 reserved, ⏰ expired). A listing shows its price and
state, a link to it, and a button to reserve it, end the reservation or, when expired, reactivate it.

🗑 Borrar varios ticks up to 25 listings and then shows their titles to confirm. Only those are
deleted, one by one, and any that changed meanwhile is left out. A list older than 10 minutes, from
before a restart or that no longer matches Wallapop has to be ticked again.

A pass does not hold any of this up.

## Reading the bot

The service reads the bot itself, and nothing else may: Telegram hands each update to one reader only.
With `WALLA_TELEGRAM_UPDATES=push` it takes the updates on `POST /telegram/update` instead, and gives
its commands on `GET /telegram/commands`. Everything the bot sends or accepts has the prefix in
`prefix` (`bot.go`), now empty.
