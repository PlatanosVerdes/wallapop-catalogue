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

Each account's inbox is read about every two minutes. The first read of an account only notes where it
is: the old conversations are not told. After that every message somebody else writes is told once,
whether it was already read in the app or not. Several in a row from one person come in one notice.

A message counts as told only when Telegram takes it. If Telegram or Wallapop fail, the next rounds try
again, waiting longer each time, up to `WALLA_RETRY_EVERY`. If the service stops in the instant between
sending a notice and noting it, that notice comes twice.

What a message is depends on its kind:

| Kind | What the bot does |
| :--- | :--- |
| `text` | Tells it, unless the owner wrote it |
| `delivery_*` | An offer, a sale or a shipping notice, see below. Nothing in what the owner buys |
| `delivery_transaction_claim_period_started` | Nothing: the buyer already has the parcel |
| `review`, `price_drop` and the site's other notices | Nothing: nobody wrote them |
| Any other | Tells it like a person's message, so that a new kind is not missed |

Something in the inbox that cannot be read gives one notice to go and look in Wallapop, and the rest is
told as usual. If `inbox.json` is lost, the account starts anew and the bot says that some notice may
have been missed. A rejected session is told once, until the inbox can be read again.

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

If Telegram does not take the outcome, only the telling is tried again, every minute. The same Telegram
message is never sent twice, even across restarts. Each conversation remembers which Wallapop user it
belongs to: if the account has another user's session by then, nothing is sent and the bot says why. The
bot remembers its last 500 messages; to answer an older one, open the conversation from the menu.

## Offers and sales

An offer notice has Wallapop's own text, the amount, and a link to accept it there: accepting asks for a
drop-off mode and a carrier, so it is not done from here. ❌ Rechazar only appears when exactly one
pending request has that buyer and that listing, and also that amount when the text has one. It asks for
a second yes and reads the offer again before each step: if it changed, was withdrawn or is no longer
pending, nothing is done. A notice about an offer that does not say which one is told as it came,
without that button. When the offer is for several listings, the notice and the confirmation say how
many, if Wallapop does.

A sale is told once per conversation. Wallapop writes those texts on its servers and its web app does
not have them, so they are recognised by their words ("has vendido", "ha comprado", "ha pagado"...). If
none matches, the first delivery notice of the conversation is told as 📦, so an unknown wording is
not missed. Later delivery steps and cancellations are not told.

## Listings

An account opens as one button per listing (🔖 reserved, ⏰ expired). A listing shows its price and
state, a link to it, and a button to reserve it, end the reservation or, when expired, reactivate it.

🗑 Borrar varios ticks up to 25 listings and then shows their titles to confirm. Only those are
deleted, one by one, and any that changed meanwhile is left out. A list older than 10 minutes, from
before a restart or that no longer matches Wallapop has to be ticked again. The report is tried until
Telegram takes it. After a restart halfway it says what was deleted and what was not, and nothing more
is deleted.

A pass does not hold any of this up.

## Reading the bot

The service reads the bot itself, and nothing else may: Telegram hands each update to one reader only.
