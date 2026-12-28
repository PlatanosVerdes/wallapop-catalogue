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

An unknown command and its answer go away with the next command or button, or after a minute or two.
What you write is never deleted unless it is in a card. Telegram only lets a bot delete for 48 hours:
what it can no longer delete stays, without its buttons if it was a card.

## Messages

Each account's inbox is read about every two minutes. The first read of an account only notes where it
is: the old conversations are not told. After that every message somebody else writes is told once,
whether it was already read in the app or not. Several in a row from one person come in one notice.

Each conversation has one card, which changes as things happen. When the person writes again, answered
or not, a new card rings at the bottom and the old one is deleted once Telegram has taken the new one.
It shows the last 6 messages of both, also those you wrote in the app, and always every new one. All
that the person said since you last wrote stays too, while it fits. "Hay
mensajes anteriores" says that there are more, and a text too long is cut with "…". 📜 Ver conversación
opens it in the menu, page by page, up to the 30 messages Wallapop gives; older ones are in the app.

An answer under way, not sent or in doubt goes along to the new card. If it has no room there, the old
card stays with it. One in doubt that Wallapop already shows counts as sent. Offers, sales and warnings
have cards of their own, which a message does not touch.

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
have been missed. A rejected session is told once, and that warning changes when the inbox can be read
again.

With `WALLA_INBOX=off` nothing is watched. When it is turned on again, what came in between is told;
delete the account's `inbox.json` first to start from now.

## Answering

Reply to a notice, or press ✏️ Responder. The text goes to that person, from the account they wrote to.
✏️ asks for the text in a message of its own, one at a time, and ✖️ Cancelar takes it away. Only text can
be sent.

Text that is not a reply goes to nobody. The bot says so, offers the last 3 conversations, and sends it
to one only after a yes. If you edit it meanwhile, the bot asks again with the new text. It stays in the
chat until then.

What you wrote appears in the card with its state. The question goes away at once, and your message only
when Telegram has taken the card that has it. If there is no room for an answer, or Telegram refuses
the card, the outcome hangs from your message instead, which stays. An answer written from the menu goes
to the card of its conversation, or gets a new one.

- ⏳: on its way.
- ✅: sent.
- Not sent: ⚠️ with the reason and 🔁 to send the same text. After 10 minutes it asks first, and says how
  old it is.
- Nobody knows, because the connection was cut halfway: ❓, and it has to be checked in Wallapop. There
  is no 🔁, because it could send it twice.
- Written while the service was down: sent if it is less than 10 minutes old. If it is older, or the
  service stopped before sending it, the bot asks first, in a card sent again so that it rings.

✖️ Descartar takes away an answer not sent or in doubt, which can no longer be sent from the bot.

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

Once an offer is rejected, answered in the app or expired, its card says so and loses its buttons. The
bot checks the older ones when something new comes in that conversation.

A sale is told once per conversation. Wallapop writes those texts on its servers and its web app does
not have them, so they are recognised by their words ("has vendido", "ha comprado", "ha pagado"...). If
none matches, the first delivery notice of the conversation is told as 📦, so an unknown wording is
not missed. Later delivery steps and cancellations are not told.

## Listings

An account opens as one button per listing: 🔖 reserved, ⏰ expired, ⏳ left to expire, 💤 seen by
nobody. A listing shows its price and state, a link to it, and buttons to reserve it, end the
reservation, delete it or, when expired, reactivate it. Opening one asks Wallapop what it allows, and
what it refuses is not offered. While it refuses everything, as with a request under way, the listing
says so.

A 💤 listing is counted apart, and has one of two reasons:

- Wallapop keeps it inactive because the account is over its limit of listings. A pass never touches it.
  ▶️ Activar asks first, and then says what Wallapop shows. The call was read from the site's code.
- It expired and the owner had asked not to renew it.

Wallapop does not let a private account hide a listing, but it hides the expired ones by itself, some
two months after they were renewed. ⏳ Dejar caducar leaves a listing out of the passes, the daily one
and `/reactivar`, so it stays visible until then. ♻️ Volver a renovar undoes it, and reactivates it right
then if it had expired. The choice is in the account's `let_expire.json`, up to 500 listings, and is
forgotten when the listing is deleted from the bot. If that file cannot be read it is moved aside, and
nothing is renewed until the bot has said so and for a day after, not to show what was meant to be
hidden.

🗑 Borrar varios ticks up to 25 listings and then shows their titles to confirm. Only those are
deleted, one by one, and any that changed meanwhile is left out. A list older than 10 minutes, from
before a restart or that no longer matches Wallapop has to be ticked again. The report is tried until
Telegram takes it. After a restart halfway it says what was deleted and what was not, and nothing more
is deleted. A listing Wallapop refuses to delete is named in the report.

A pass does not hold any of this up.

## Holidays

🏖 Modo vacaciones is Wallapop's own mode, for one account or all of them. It does not hide the
listings: nobody can buy them, and buyers read in the chat that the seller is on holiday. The bot shows
Wallapop's own conditions before asking for the yes, and does not go on without them.

It lasts until the end of a day, up to 45 days ahead, picked from the buttons or written like `15/1` or
`15/01/2027`. Days are those of the service's `TZ`. Afterwards the bot reads it again and tells what
Wallapop shows, account by account. The bot keeps no copy: it reads the mode each time the menu opens,
and leaves it out of the menu if Wallapop does not answer within 4 seconds. While it is on, the menu has
buttons to change the date or end it.

Notices and passes go on as usual, and the bot answers nobody. The call that changes the mode was read
from the site's code.

## Reading the bot

The service reads the bot itself, and nothing else may: Telegram hands each update to one reader only.
