# The bot

[@catapopbot](https://t.me/catapopbot) belongs to this service alone and answers only the owner's chat
(`WALLA_TELEGRAM_CHAT`); anybody else gets silence. Press Start on it once: Telegram refuses the notices
of a bot nobody started. They wait, and go out right after.

| Command | What it does |
| :--- | :--- |
| `/menu`, `/start` | The menu: what each account has, and buttons for the rest |
| `/mensajes` | The latest conversations of each account |
| `/estado` | The accounts, with how long each session lasts |
| `/reactivar` | A pass right now, also in the accounts with their renewals off; the menu shows the outcome when it ends |

The menu is a single message that changes in place, like wallabot's. A command deletes itself and the
old menu, and shows the menu again at the bottom.

An unknown command and its answer go away with the next command or button, or after a minute or two.
What you write is never deleted unless it is in a card. Telegram only lets a bot delete for 48 hours:
what it can no longer delete stays, without its buttons if it was a card.

The menu has a line per account not hidden with its active listings, those expired and those inactive, and what needs the owner: a
session to sign in again, a pass that failed, or the holidays. "Renovar N caducados" shows only when there
is something to renew. It counts neither what is left to expire nor the accounts hidden or with their renewals off,
and a pass started from it leaves those accounts alone. A pass does not cover the screen if you moved on.
There is a button per account with its name, or just 📦 Anuncios when only one shows.

Texts are short and say nothing twice: the text says what there is, and the buttons what can be done. With
several accounts a notice ends in "para" and the account's name; with a single one the name never shows.
Labels, toasts and what follows a full stop or a colon begin with a capital; what a person or Wallapop wrote
stays as it is.

Each action has one icon, the same everywhere, in the table of `look.go`. There is none in the switches, which have
✅ or ⬜, in ‹ Volver and ‹ Menú, in the links to Wallapop, in the yes of a question, or in what is chosen from a list, like
an account or a number of days. A message has one blue button at most, the likely next step. Green accepts or pays, and red
cannot be undone. A label that would be cut on a phone gets a row of its own.

What cannot be undone, costs money or writes to somebody asks first, naming the listing, its price, the
person and the account. Only an answer written in a card goes at once, and so does its Reintentar while it is
recent. A yes does not count during the first second, so that a double tap does not answer a question nobody
read: it says "Léelo antes". A second yes to the same question does nothing.

## Accounts

Cuentas lists the accounts, each with its session, and leads to the holidays. Inside an account are its
session, its last pass and three switches, ✅ on and ⬜ off, all on at first. A tap changes one in place, and
says what it means:

| Switch | While it is off |
| :--- | :--- |
| Mensajes | Messages from people are not told, because they already arrive in the app |
| Ofertas | Offers and what happens to them are not told. The card of an offer already in the chat is still brought up to date, without ringing |
| Renovar | The daily pass renews nothing. `/reactivar` and the buttons of a listing still do |

A paid sale always rings, whatever is off: it has a deadline. So does a delivery notice the bot cannot
tell from one.

The inbox is still read while a switch is off. Turning it on again tells only what arrives from then on:
what came in between, or was waiting to be told when it was turned off, never is. Something from the
minute before may still be, as the two clocks may differ. A conversation with a
message and an offer follows both switches, each for its own part. Answering, Chat and `/mensajes`
work as always, and how an answer went is always told. So is a session that has to be signed in again.
The warnings that something may be missing are always told too, because it could be a sale.

If the switches cannot be read the bot says so once. Everything is told but nothing is renewed, until one
is pressed or Guardar así saves them all on.

Ocultar takes an account out of the menu, Mensajes, the buttons of Vacaciones and the people offered for a
text to nobody, and its messages and offers are not told, as if their switches were off. Mostrar brings it
back with its switches as they were, and what came in between is not told. A hidden account stays in Cuentas,
marked "oculta". Its session is kept, Renovar goes on as it says there, and `/reactivar` also goes over it.
Sales, a rejected session and the warnings that something may be missing are still told, and the cards in the
chat keep working. Todas, in Vacaciones, includes it. The only account cannot be hidden.

➕ Añadir asks for a session, the value of the cookie `__Secure-next-auth.session-token` of
es.wallapop.com (see [the session](pass.md)). It only counts as the answer to that question. Your message
is deleted first. If Telegram does not let the bot, it asks you to do it, and while Telegram fails it tries
every minute, also after a restart. The session is renewed once to know
whose it is, and the account is added only after a yes. Until then it is only in memory: ‹ Volver, 10
minutes or a restart forget it. The new account starts working at once, and its old conversations are not
told.

Nueva sesión, in an account and in the warning of a rejected session, takes a new one the same way.
It has to be of the same Wallapop user.

A session written anywhere else, to a person, to nobody or under a photo or a file, is deleted the same way
and never sent. The bot knows it by its looks: whole, in several lines, inside a link, or a piece of 120
characters or more. It does not see a shorter piece, what a file has inside, or a message edited later.

Quitar asks first, and changes nothing in Wallapop. It warns of offers still waiting. What the
account has under way ends before it goes. Its messages stay without buttons, and an answer to them is
refused. The last account cannot be removed. Buttons of a removed account, or of an older version that had
its position, do nothing.

## Messages

Each account's inbox is read about every two minutes. The first read of an account only notes where it
is: the old conversations are not told. After that every message somebody else writes is told once,
whether it was already read in the app or not. Several in a row from one person come in one notice.

Each conversation has one card, which changes as things happen. When the person writes again, answered
or not, a new card rings at the bottom and the old one is deleted once Telegram has taken the new one.
It shows the last 6 messages of both, also those you wrote in the app, and always every new one. All
that the person said since you last wrote stays too, while it fits. A "…" on its own says that there are
more before, and a text too long is cut with one. Chat
opens it in the menu, page by page, up to the 30 messages Wallapop gives; older ones are in the app.

An answer under way, not sent or in doubt goes along to the new card. If it has no room there, the old
card stays with it. One in doubt that Wallapop already shows counts as sent. Offers, sales and warnings
have cards of their own. The next message or offer of the conversation removes the card of an offer that
is over, unless it has an answer not sent, refused or in doubt.

Under a card there are Responder, Chat and Wallapop, which opens the offer when there is one, and the
listing otherwise. A sale has Elegir envío instead. Where the owner is the buyer there is also Hacer oferta.

Mensajes lists the conversations of all the accounts not hidden together, 10 to a page, the newest first, each with
its time, `Ayer` or its date. 🔵 marks those where the other person wrote last, and Pendientes leaves only
those. Marcar todo leído takes the marks away until somebody writes again. It stays in the bot: Wallapop is not
told. The account is named when more than one is shown. If an account cannot be read it says
so, and shows those of the others.

A message counts as told only when Telegram takes it. If Telegram or Wallapop fail, the next rounds try
again, waiting longer each time, up to `WALLA_RETRY_EVERY`. If the service stops in the instant between
sending a notice and noting it, that notice comes twice.

What a message is depends on its kind:

| Kind | What the bot does |
| :--- | :--- |
| `text` | Tells it, unless the owner wrote it |
| `delivery_*` | An offer, a sale or a shipping notice, see below. In what the owner buys, only the offers |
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

Reply to a notice, or press Responder. The text goes to that person, from the account they wrote to.
The button asks for the text in a message of its own, one at a time, and Cancelar takes it away. Only text can
be sent.

Text that is not a reply goes to nobody. The bot asks who it is for, among the last 3 conversations, and
sends it only after a yes. Para nadie takes the question away, and Otra persona opens Mensajes. If you edit
it meanwhile, the bot asks again with the new text. It stays in the chat until then.

If that text has the link of a Wallapop listing, it is [to make an offer](#an-offer-you-make) for it. While
the bot is asking what to say to somebody, or as a reply, it is text like any other.

What you wrote appears in the card with its state. The question goes away at once, and your message only
when Telegram has taken the card that has it. If there is no room for an answer, or Telegram refuses
the card, the outcome hangs from your message instead, which stays. An answer written from the menu goes
to the card of its conversation, or gets a new one.

- ⏳: on its way.
- ✓: sent.
- Not sent: ⚠️ with the reason, and Reintentar to send the same text. It goes at once if the text is less than
  10 minutes old. If it is older, the bot asks first and says how old it is.
- Nobody knows, because the connection was cut halfway: ❓, and it has to be checked in Wallapop. There
  is no Reintentar, because it could send it twice.
- Written while the service was down: sent if it is less than 10 minutes old. If it is older, or the
  service stopped before sending it, the bot asks first, in a card sent again so that it rings.

Descartar takes away an answer not sent or in doubt, which can no longer be sent from the bot. When
several wait, they and their buttons are numbered.

If Telegram does not take the outcome, only the telling is tried again, every minute. The same Telegram
message is never sent twice, even across restarts. Each conversation remembers which Wallapop user it
belongs to: if the account has another user's session by then, nothing is sent and the bot says why. The
bot remembers its last 500 messages; to answer an older one, open the conversation from the menu.

## Offers and sales

A price offer and a paid sale are two things, with ids that have nothing to do with each other.

### 💶 An offer

Nobody has paid yet. The first line of its card says how it stands, and then come the listing, how much is offered
of what you ask, and by whom:

| | |
| :--- | :--- |
| 💶 | It waits for you |
| ⏳ | Your answer is on its way, or it is the other person's turn |
| ✅ ❌ ⌛ 🛒 | Accepted, rejected, expired, bought |
| ⚠️ | Your answer was not sent |
| ❓ | Nobody knows, or a status the bot does not know, as Wallapop writes it |

It has a button only for what Wallapop lets you do right then: Aceptar, Proponer, which is a counter-offer, and
Rechazar. If the offer cannot be read, the notice comes with the text of the chat and the
link, and the card gets its price and buttons once it can: it is tried up to 10 times, and again with any
news in that conversation.

- Accepting and rejecting ask first, with the listing, the person and the account. Once accepted, the
  buyer has 24 hours to buy at that price. The listing is not reserved meanwhile, so somebody else may
  buy it.
- Proponer asks for an amount, like `95` or `95,50`: more than what is offered, and no more than what you ask.
  Then it asks for a yes.

The offer is read again before each step. If its price or its listings changed, or it no longer waits
for you, nothing is sent and the card shows it as it is now. A question takes one yes, also after a
restart, and pressing it again sends nothing. Nor is anything sent if the session is now of another
Wallapop user. The card says ⏳ Enviando… meanwhile, and then what Wallapop shows:

- Done: how the offer stands now, without its buttons. Accepting carries no price, so if the buyer
  changed it at that moment the card warns with both prices.
- Refused: ⚠️ with the reason, and the buttons again if it still can be answered.
- Nobody knows, because of a timeout or an error on their side, or because the service stopped halfway:
  ❓, without buttons, and it has to be checked in Wallapop. The next news about that offer brings the
  card up to date.

There is one card per offer. A new price or an acceptance rings in a new card that replaces the old one,
once for each price and even if Wallapop gives no buttons for it; what you did yourself, a rejection or an
expiry change it in place. A change Telegram does not take is tried again. The bot also looks at the other
offers of a conversation when there is news about an offer or a sale in it. A notice that does not say
which offer it is about is told as it came.

The buttons of cards from v2026.12.28.2 or older do nothing but say to look in Wallapop: they would have
cancelled a paid sale. The calls that accept, reject and counter-offer were read from the site's code.

### An offer you make

It costs nothing: if the seller accepts, you have 24 hours to buy in Wallapop, which the bot never does. There
are two ways to make one:

- Hacer oferta, in a conversation where the other person sells. Whether Wallapop allows it is read when it is
  pressed, not for every message, so the button can answer `Este anuncio no admite ofertas`,
  or `Ya tienes una oferta por este anuncio`: Wallapop takes one at a time.
- The link of a listing written to the bot, also inside the text the app shares. The bot shows its title and
  price, with a button for each account that can make an offer. The one that sells it never can, nor one whose
  listings cannot be read to know. The bot only opens es.wallapop.com, with the name of the listing in the
  link, and follows no redirect to another site. The seller's name shows if that account has any conversation
  with them, and otherwise with their first message. A text with two listings is not taken, and a hidden
  account is not offered.

Then it asks how much, less than the price and from 70 % of it, and for a yes. The price and whether an offer
is allowed are read again right before sending; if the price changed, it asks again. Wallapop takes about 10
a day.

The id of an offer is chosen by the bot and saved before sending it, so neither a second yes nor a restart
makes another. When nobody knows if it arrived, its state is read with that id on each round, and the card says
❓ until it is found. It is never sent again. Each account has one offer at a time for a listing: while one waits,
is accepted or is in doubt there is no other. The doubt only ends when Wallapop has answered 10 times that it
does not have it, so a failure to read keeps it.

Its card is like any other offer's, with `(vende)` next to the person. It rings when the seller accepts,
rejects or proposes another price, with Aceptar, Proponer and Rechazar only if Wallapop allows them. Comprar
opens Wallapop once accepted, and Otra oferta starts again after a rejection or an expiry.

### 🛒 A sale

The buyer has paid, and a shipping method has to be chosen in Wallapop before the deadline the card shows.
The bot only gives the link: it can neither choose it nor turn the sale down. This card needs exactly one
pending request from that buyer for that listing; otherwise the notice is told as it came. When it is for
several listings, it says how many, if Wallapop does.

A sale is told once per conversation. Wallapop writes those texts on its servers and its web app does
not have them, so they are recognised by their words ("has vendido", "has hecho una venta", "ha
pagado"...). If none matches, the first delivery notice of the conversation is told as 📦, so an unknown
wording is not missed. Later delivery steps and cancellations are not told.

## Listings

An account opens as one button per listing, 10 to a page: first ⏰ expired, then 💤 seen by nobody, 🔖
reserved, and the rest. The list is read again on entering when it is over a minute old. A listing shows
its price, what is not normal in it, a link to it, and buttons to reserve it, end the reservation, delete
it or, when expired, renew it. Opening one asks Wallapop what it allows, and
what it refuses is not offered. While it refuses everything, as with a request under way, the listing
says so.

The menu and the account count the same: inactivos are those over the limit, and caducados all the
expired ones, also those left to expire. The menu goes by the newest of the last pass and the last list
read. A 💤 listing has one of two reasons:

- Wallapop keeps it inactive because the account is over its limit of listings. A pass never touches it.
  Activar asks first, and then says what Wallapop shows. The call was read from the site's code.
- It expired and the owner had asked not to renew it.

Wallapop does not let a private account hide a listing, but it hides the expired ones by itself, some two
months after they were renewed. Every listing has a switch, "Se renueva". Off, it leaves the listing out of
the passes, the daily one and `/reactivar`, so it stays visible until then. On again it undoes it. An
expired one has Renovar instead, which renews it right then and from then on. It says so when the renewals
of the account are off. The choice is in the account's `let_expire.json`, up to 500 listings, and is
forgotten when the listing is deleted from the bot. If that file cannot be read it is moved aside, and
nothing is renewed until the bot has said so and for a day after, not to show what was meant to be hidden.

Borrar varios ticks up to 25 listings, across the pages, and then shows their titles to confirm. Only those are
deleted, one by one, and any that changed meanwhile is left out. A list older than 10 minutes, from
before a restart or that no longer matches Wallapop has to be ticked again. The report is tried until
Telegram takes it. After a restart halfway it says what was deleted and what was not, and nothing more
is deleted. A listing Wallapop refuses to delete is named in the report.

A pass does not hold any of this up.

## Holidays

Vacaciones, in Cuentas and in each account, is Wallapop's own mode, for one account or all of them at once.
It does not hide the listings: nobody can buy them, and buyers read in the chat that the seller is on
holiday. The bot shows Wallapop's own conditions before asking for the yes, and does not go on without them.

It lasts until the end of a day, up to 45 days ahead, picked from the buttons or written like `15/1` or
`15/01/2027`. Days are those of the service's `TZ`. Afterwards the bot reads it again and tells what
Wallapop shows, account by account. The bot keeps no copy: it reads the mode each time the menu opens,
and leaves it out of the menu if Wallapop does not answer within 4 seconds. While it is on, the menu has a
button to change the date or end it.

Notices and passes go on as usual, and the bot answers nobody. The call that changes the mode was read
from the site's code.

## Reading the bot

The service reads the bot itself, and nothing else may: Telegram hands each update to one reader only.
