package main

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// The offers the owner makes as a buyer. Once made they are like any other, see offers.go.
const (
	// viewBuy chooses the account for a pasted listing.
	viewBuy = "buy"

	pressBid = "bid"
	// pressBidYes carries the question it answers.
	pressBidYes  = "bid!"
	pressBidBack = "nobid"

	laneListing = "listing"
)

var bidPresses = map[string]bool{pressBid: true, pressBidYes: true, pressBidBack: true}

const (
	makeBid     = "Hacer oferta"
	noOffers    = "Este anuncio no admite ofertas"
	hasOffer    = "Ya tienes una oferta por este anuncio"
	noListing   = "Ese anuncio ya no está en Wallapop"
	unreadTerms = "No he podido leer el anuncio, prueba otra vez"
	newPrice    = "El precio ha cambiado, míralo"
)

// unsent is an offer that Wallapop does not have, still to be made or refused.
func unsent(deal inbox.Deal) bool {
	return deal.New && (deal.State == inbox.DealOpen || deal.State == inbox.DealDraft)
}

// toRead is an offer that Wallapop may have and has not shown.
func toRead(deal inbox.Deal) bool { return !deal.Read() || (deal.New && !unsent(deal)) }

func listingTitle(chat wallapop.Conversation) string {
	return bold(itemTitle(chat)) + ", " + telegram.Escape(euros(chat.Price))
}

// fromLine names who sells, when it is known, and the account that pays.
func (b *botState) fromLine(a *account.Account, chat wallapop.Conversation) string {
	line := chat.With
	if label := b.label(a); label != "" {
		if line == "" {
			line = "Desde " + label
		} else {
			line += ", desde " + label
		}
	}
	if line == "" {
		return ""
	}
	return "\n" + telegram.Escape(telegram.Cut(line, 2*nameLimit))
}

// listingsIn finds the pasted listings, unless the owner was writing to somebody.
func (b *botState) listingsIn(req commands.Request) []string {
	if prompt, open := b.book.Find(b.book.OpenPrompt()); open && prompt.Chat.ID != "" && prompt.Counter == "" {
		return nil
	}
	return wallapop.ListingsIn(req.Args)
}

func (b *botState) showListing(ctx context.Context, message int64, slug string) {
	p, chat := b.listingPanel(ctx, slug)
	id, err := b.place(ctx, message, 0, p)
	if err != nil {
		b.log.Error("could not show a listing", "err", err)
		return
	}
	if chat.ItemID != "" {
		b.tie(id, inbox.Link{Chat: chat, Buy: true})
	}
}

// listingPanel offers the accounts that can make an offer for a listing, never the one it belongs to.
func (b *botState) listingPanel(ctx context.Context, slug string) (panel, wallapop.Conversation) {
	accounts := b.visible()
	if len(accounts) == 0 {
		return b.hiddenPanel(), wallapop.Conversation{}
	}
	var item wallapop.Listing
	var err error
	for _, a := range accounts {
		item, err = bounded(ctx, b, a, readLimit, func(ctx context.Context) (wallapop.Listing, error) {
			shop, err := b.shop(ctx, a)
			if err != nil {
				return wallapop.Listing{}, err
			}
			return shop.Listing(ctx, slug)
		})
		if err == nil || errors.Is(err, wallapop.ErrNotFound) {
			break
		}
		b.log.Error("could not read a listing", "account", a.Name, "err", err)
	}
	open := []telegram.Button{openWallapop(itemURL(slug))}
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		return panel{text: noListing}, wallapop.Conversation{}
	case err != nil:
		return panel{text: "⚠️ No he podido leer el anuncio: " + reason(err), keys: keyboard(open)}, wallapop.Conversation{}
	}

	terms, failed := make([]wallapop.Terms, len(accounts)), make([]error, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() {
			items, err := b.load(ctx, a)
			if _, own := find(items, item.ID); err == nil && !own {
				terms[i], err = b.readTerms(ctx, a, item.ID)
			}
			failed[i] = err
		})
	}
	wg.Wait()

	var from []telegram.Button
	trouble, standing := "", ""
	for i, a := range accounts {
		switch {
		case failed[i] != nil:
			trouble += "\n⚠️ " + named(b.label(a), reason(failed[i]))
		case terms[i].HasOffer:
			line := hasOffer
			if b.label(a) != "" {
				line = named(b.label(a), "ya tiene una oferta por este anuncio")
			}
			standing += "\n" + line
		case terms[i].CanOffer:
			item.Price = terms[i].Price
			label := makeBid
			if name := b.label(a); name != "" {
				label = "Ofrecer con " + name
			}
			from = append(from, nav(iconOffer+label, viewOf(viewBuy, refOf(a.Name))))
		}
	}
	if len(from) == 1 {
		from[0].Style = blue
	}
	chat := wallapop.Conversation{ItemID: item.ID, Item: item.Title, ItemSlug: slug, Price: item.Price, WithID: item.SellerID}
	text := listingTitle(chat) + standing + trouble
	if len(from) == 0 && standing+trouble == "" {
		text += "\n" + noOffers
	}
	return panel{text: text, keys: keyboard(append(inPairs(from), open)...)}, chat
}

func (b *botState) readTerms(ctx context.Context, a *account.Account, item string) (wallapop.Terms, error) {
	return bounded(ctx, b, a, readLimit, func(ctx context.Context) (wallapop.Terms, error) {
		shop, err := b.shop(ctx, a)
		if err != nil {
			return wallapop.Terms{}, err
		}
		return shop.Terms(ctx, item)
	})
}

// onBuy goes on with a pasted listing from the chosen account.
func (b *botState) onBuy(ctx context.Context, press commands.Press, args []string) (string, error) {
	link, ok := b.book.Find(press.Message.MessageID)
	if !ok || !link.Buy || link.Deal.Offer.ID != "" || len(args) != 1 {
		return oldButton, nil
	}
	a, ok := b.accountAt(args[0])
	if !ok || hidden(a) {
		return accountGone, nil
	}
	done, ok := a.Use()
	if !ok {
		return accountGone, nil
	}
	defer done()
	chat, err := b.buyerChat(ctx, a, link.Chat)
	if err != nil {
		b.log.Error("could not prepare an offer", "err", err)
		return unreadTerms, nil
	}
	defer b.lockDeals(a)()
	return b.startBid(ctx, a, inbox.Link{Message: link.Message, Account: a.Name, Chat: chat, Buy: true})
}

// buyerChat finds the conversation the account already has about a listing, or notes whose offer it is.
func (b *botState) buyerChat(ctx context.Context, a *account.Account, listing wallapop.Conversation) (wallapop.Conversation, error) {
	talks, err := b.talks(ctx, a)
	if err != nil {
		return wallapop.Conversation{}, err
	}
	at := slices.IndexFunc(talks, func(c wallapop.Conversation) bool { return c.ItemID == listing.ItemID && !c.Mine })
	if at >= 0 {
		return talks[at], nil
	}
	// Only another conversation with the seller has their name.
	at = slices.IndexFunc(talks, func(c wallapop.Conversation) bool { return c.WithID != "" && c.WithID == listing.WithID })
	if at >= 0 {
		listing.With = talks[at].With
	}
	listing.SelfID, err = bounded(ctx, b, a, readLimit, func(ctx context.Context) (string, error) {
		shop, err := b.shop(ctx, a)
		if err != nil {
			return "", err
		}
		return shop.UserID(ctx)
	})
	return listing, err
}

// standingBid says that there is another offer for a listing, or that there may be one.
func (b *botState) standingBid(ctx context.Context, a *account.Account, item string) string {
	for _, link := range b.book.Cards() {
		deal := link.Deal
		if link.Account != a.Name || link.Chat.Mine || link.Chat.ItemID != item || deal.Offer.ID == "" || unsent(deal) || deal.Offer.Closed() {
			continue
		}
		offer, err := b.refreshOffer(ctx, a, link)
		switch {
		case errors.Is(err, wallapop.ErrNotFound) && (!deal.New || deal.Tries >= unreadTries):
		case err != nil && deal.New:
			return "No sé si ha llegado la anterior, compruébalo en Wallapop"
		case err != nil || !offer.Closed():
			return hasOffer
		}
	}
	return ""
}

// checkBid reads whether the account may offer, and says why not. The lock on the offers must be held.
func (b *botState) checkBid(ctx context.Context, a *account.Account, chat wallapop.Conversation) (terms wallapop.Terms, problem string) {
	if problem := b.standingBid(ctx, a, chat.ItemID); problem != "" {
		return terms, problem
	}
	terms, err := b.readTerms(ctx, a, chat.ItemID)
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		return terms, noListing
	case err != nil:
		b.log.Error("could not read whether a listing takes offers", "err", err)
		return terms, unreadTerms
	case terms.HasOffer:
		return terms, hasOffer
	case !terms.CanOffer:
		return terms, noOffers
	}
	return terms, ""
}

// startBid asks how much to offer. A listing gets a card, where its prompt can be cancelled. The lock on
// the offers must be held.
func (b *botState) startBid(ctx context.Context, a *account.Account, link inbox.Link) (string, error) {
	// It may be showing why the last price was not good.
	b.redraw(ctx, link.Message)
	terms, problem := b.checkBid(ctx, a, link.Chat)
	if problem != "" {
		return problem, nil
	}
	link.Chat.Price = terms.Price
	if link.Buy && link.Deal.Offer.ID == "" {
		b.cards.Lock()
		id, err := b.putCard(ctx, link, b.book.Answers(link.Message), firmly, 0)
		b.cards.Unlock()
		if err != nil {
			return "", err
		}
		link.Message = id
	}
	text := "¿Cuánto ofreces? Pide " + telegram.Escape(euros(terms.Price)) + ", mínimo " + telegram.Escape(euros(wallapop.LowestOffer(terms.Price))) +
		"\n" + itemName(link.Chat) + b.fromLine(a, link.Chat)
	return "", b.openPrompt(ctx, text, inbox.Link{Account: a.Name, Chat: link.Chat, Card: link.Message, Counter: wallapop.NewOfferID(), Buy: true})
}

func tooLow(asking, amount wallapop.Price) string {
	if lowest := wallapop.LowestOffer(asking); amount.Cents() < lowest.Cents() {
		return telegram.Escape(euros(amount) + " es menos del mínimo, " + euros(lowest))
	}
	return ""
}

// bidProblem is why a price cannot be offered, empty when it can.
func bidProblem(asking, amount wallapop.Price) string {
	if amount.Cents() >= asking.Cents() {
		return telegram.Escape(euros(amount) + " no es menos de lo que pide, " + euros(asking))
	}
	return tooLow(asking, amount)
}

func (b *botState) bidAgain(a *account.Account, chat wallapop.Conversation, problem string) panel {
	return panel{
		text: "⚠️ " + problem + ". No he enviado nada\n" + itemName(chat) + b.fromLine(a, chat),
		keys: keyboard([]telegram.Button{backTo(pressCard), styled(iconOffer+"Otro precio", pressBid, blue)}),
	}
}

// onBidPrice takes the price written for an offer, and asks before making it.
func (b *botState) onBidPrice(ctx context.Context, a *account.Account, req commands.Request, prompt inbox.Link) {
	defer b.lockDeals(a)()
	b.closeAnswered(ctx, inbox.Reply{To: req.ReplyTo})
	card, ok := b.book.Card(prompt.Message)
	// The same prompt answered twice is about the same offer.
	if made, again := b.book.Offer(a.Name, prompt.Counter); again {
		card, ok = made, made.Deal.State == inbox.DealDraft
	}
	if !ok {
		return
	}
	amount, err := wallapop.ParsePrice(req.Args)
	problem := bidProblem(prompt.Chat.Price, amount)
	if err != nil {
		problem = "«" + telegram.Escape(telegram.Cut(req.Args, nameLimit)) + "» no es un precio"
	}
	if problem != "" {
		err = b.coverCard(ctx, card.Message, b.bidAgain(a, prompt.Chat, problem))
	} else {
		draft := inbox.Link{Account: a.Name, Chat: prompt.Chat}
		if unsent(card.Deal) || (card.Buy && card.Deal.Offer.ID == "") {
			draft.Message, draft.Buy = card.Message, card.Buy
		}
		draft.Deal = inbox.Deal{State: inbox.DealDraft, New: true,
			Offer: wallapop.Offer{ID: prompt.Counter, Price: amount, Asking: prompt.Chat.Price, Items: 1}}
		if draft.Message == 0 {
			b.redraw(ctx, card.Message)
		}
		err = b.askBid(ctx, a, draft)
	}
	if err != nil {
		b.log.Error("could not show an offer to make", "err", err)
		return
	}
	_ = b.bot.To(req.ChatID()).Delete(ctx, req.MessageID)
}

// askBid shows the question about an offer, in a card of its own when it has none.
func (b *botState) askBid(ctx context.Context, a *account.Account, draft inbox.Link) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	draft.Deal.Question = rand.Text()
	return b.cover(ctx, draft, question("¿Ofrecer "+offered(draft.Deal.Offer)+"?\n"+itemName(draft.Chat)+b.fromLine(a, draft.Chat),
		pressBidBack, styled("Sí, ofrecer", pressBidYes+" "+draft.Deal.Question, green)))
}

func (b *botState) onBid(ctx context.Context, a *account.Account, message int64, verb, which string) (string, error) {
	defer b.lockDeals(a)()
	link, ok := b.book.Card(message)
	if !ok || b.contentOf(link) == "" {
		return oldButton, nil
	}
	switch {
	case verb == pressBid:
		if !slices.ContainsFunc(offerRow(link), func(button telegram.Button) bool { return button.Data == pressBid }) {
			b.redraw(ctx, link.Message)
			return oldButton, nil
		}
		return b.startBid(ctx, a, link)
	case link.Deal.State != inbox.DealDraft || (verb == pressBidYes && which != link.Deal.Question):
		b.redraw(ctx, link.Message)
		return "Esa pregunta ya no vale", nil
	case verb == pressBidBack && link.Buy:
		link.Deal = inbox.Deal{}
		b.tie(link.Message, link)
		b.redraw(ctx, link.Message)
		return "", nil
	case verb == pressBidBack && b.owes(link.Message):
		b.redraw(ctx, link.Message)
		return "", nil
	case verb == pressBidBack:
		b.cards.Lock()
		defer b.cards.Unlock()
		b.dropCard(ctx, link)
		return "", nil
	}
	return b.makeOffer(ctx, a, link, which)
}

// makeOffer makes a confirmed offer, unless the price or what Wallapop allows is not what the owner saw.
func (b *botState) makeOffer(ctx context.Context, a *account.Account, link inbox.Link, question string) (string, error) {
	terms, problem := b.checkBid(ctx, a, link.Chat)
	seen := link.Deal.Offer
	switch {
	case problem != "":
		return problem, nil
	case terms.Price.Cents() != seen.Asking.Cents():
		link.Chat.Price, link.Deal.Offer.Asking = terms.Price, terms.Price
		b.tie(link.Message, link)
		if problem := bidProblem(terms.Price, seen.Price); problem != "" {
			return newPrice, b.coverCard(ctx, link.Message, b.bidAgain(a, link.Chat, problem))
		}
		return newPrice, b.askBid(ctx, a, link)
	}
	switch err := b.startAnswer(ctx, link.Message, question); {
	case errors.Is(err, inbox.ErrNotThere):
		b.redraw(ctx, link.Message)
		return "Esa pregunta ya no vale", nil
	case err != nil:
		b.log.Error("could not save that an offer is being made", "err", err)
		return "No lo puedo guardar, no he ofrecido nada", nil
	}

	failed := b.writeAnswer(ctx, a, link, pressBidYes, seen.Price)
	if failed != nil {
		b.log.Error("could not make an offer", "err", failed)
	}
	now, unread := b.readOffer(ctx, a, link.Chat, seen.ID)
	if unread != nil {
		b.log.Error("could not check how an offer went", "err", unread)
	}
	deal, toast := offerMade(link, now, failed, unread)
	b.saveDeal(ctx, link.Message, deal, firmly)
	return toast, nil
}

// offerMade goes by what Wallapop shows, whatever the call answered.
func offerMade(link inbox.Link, now wallapop.Offer, failed, unread error) (deal inbox.Deal, toast string) {
	if unread == nil {
		link.Deal = dealOf(link, now)
		deal = link.Deal
		deal.Rung = link.Ring()
		return deal, "Oferta enviada"
	}
	deal = link.Deal
	deal.State, deal.Question = inbox.DealOpen, ""
	if failed != nil && !errors.Is(failed, wallapop.ErrOutcomeUnknown) {
		deal.Outcome = "⚠️ Wallapop no la ha enviado: " + reason(failed)
		return deal, "Wallapop no la ha enviado"
	}
	deal.State = inbox.DealUnsure
	deal.Outcome = "❓ No sé si ha llegado. " + checkOffer
	if failed == nil {
		deal.Outcome = "❓ Enviada, pero no he podido ver cómo ha quedado. " + checkOffer
	}
	return deal, "Compruébalo en Wallapop"
}

// offerRow is what can be done about the offer of a card, or to make one.
func offerRow(link inbox.Link) []telegram.Button {
	fresh := link.Deal.Offer.ID == "" && (link.Live || link.Buy) && !link.Chat.Mine && link.Chat.ItemID != ""
	if fresh || link.Deal.State == inbox.DealDraft {
		return []telegram.Button{nav(iconOffer+makeBid, pressBid)}
	}
	return dealRow(link)
}

// joinTalk gives an offer made from the bot its conversation, known once the chat talks about it.
func (b *botState) joinTalk(card, news inbox.Link) bool {
	if card.URL != "" {
		return false
	}
	b.cards.Lock()
	defer b.cards.Unlock()
	card, ok := b.book.Card(card.Message)
	if ok {
		card.Chat, card.URL = news.Chat, news.URL
		b.tie(card.Message, card)
	}
	return ok
}
