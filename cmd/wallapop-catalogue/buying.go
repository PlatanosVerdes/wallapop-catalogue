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
	noListing   = "Ese anuncio ya no está en Wallapop"
	unreadTerms = "No he podido leer el anuncio, prueba otra vez"
	newPrice    = "El precio ha cambiado, míralo"
)

// unsent is an offer that Wallapop does not have, still to be made or refused.
func unsent(deal inbox.Deal) bool { return deal.New && deal.State != inbox.DealUnsure }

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

// listingTo finds a pasted listing, unless the owner was writing to somebody.
func (b *botState) listingTo(req commands.Request) (slug string, ok bool) {
	if prompt, open := b.book.Find(b.book.OpenPrompt()); open && prompt.Chat.ID != "" && prompt.Counter == "" {
		return "", false
	}
	return wallapop.ListingIn(req.Args)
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
	var item wallapop.Item
	err := errAccountGone
	accounts := b.accounts.List()
	for _, a := range accounts {
		item, err = bounded(ctx, b, a, readLimit, func(ctx context.Context) (wallapop.Item, error) {
			shop, err := b.shop(ctx, a)
			if err != nil {
				return wallapop.Item{}, err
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
	trouble := ""
	for i, a := range accounts {
		switch {
		case failed[i] != nil:
			trouble += "\n⚠️ " + named(b.label(a), reason(failed[i]))
		case terms[i].CanOffer:
			item.Price = terms[i].Price
			label := makeBid
			if name := b.label(a); name != "" {
				label = "Con " + name
			}
			from = append(from, nav(label, viewOf(viewBuy, refOf(a.Name))))
		}
	}
	chat := wallapop.Conversation{ItemID: item.ID, Item: item.Title, ItemSlug: slug, Price: item.Price}
	text := listingTitle(chat) + trouble
	if len(from) == 0 && trouble == "" {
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
	if !ok {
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
	listing.SelfID, err = bounded(ctx, b, a, readLimit, func(ctx context.Context) (string, error) {
		shop, err := b.shop(ctx, a)
		if err != nil {
			return "", err
		}
		return shop.UserID(ctx)
	})
	return listing, err
}

// checkBid reads whether the account may offer, and says why not.
func (b *botState) checkBid(ctx context.Context, a *account.Account, chat wallapop.Conversation) (terms wallapop.Terms, problem string) {
	doubt := func(l inbox.Link) bool {
		return l.Account == a.Name && l.Chat.ItemID == chat.ItemID && l.Deal.New &&
			(l.Deal.State == inbox.DealAnswering || (l.Deal.State == inbox.DealUnsure && l.Deal.Tries < unreadTries))
	}
	if slices.ContainsFunc(b.book.Cards(), doubt) {
		return terms, "No sé si ha llegado la anterior, compruébalo en Wallapop"
	}
	terms, err := b.readTerms(ctx, a, chat.ItemID)
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		return terms, noListing
	case err != nil:
		b.log.Error("could not read whether a listing takes offers", "err", err)
		return terms, unreadTerms
	case !terms.CanOffer:
		return terms, noOffers
	}
	return terms, ""
}

// startBid asks how much to offer. A listing gets a card, where its prompt can be cancelled.
func (b *botState) startBid(ctx context.Context, a *account.Account, link inbox.Link) (string, error) {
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
		keys: keyboard([]telegram.Button{backTo(pressCard), nav("Otro precio", pressBid)}),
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
		if card.Deal.New || (card.Buy && card.Deal.Offer.ID == "") {
			draft.Message, draft.Buy = card.Message, card.Buy
		}
		draft.Deal = inbox.Deal{State: inbox.DealDraft, Buying: true, New: true,
			Offer: wallapop.Offer{ID: prompt.Counter, Price: amount, Asking: prompt.Chat.Price, Items: 1}}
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
	deal, toast := offerMade(link.Deal, now, failed, unread)
	b.saveDeal(ctx, link.Message, deal, firmly)
	return toast, nil
}

// offerMade goes by what Wallapop shows, whatever the call answered.
func offerMade(draft inbox.Deal, now wallapop.Offer, failed, unread error) (deal inbox.Deal, toast string) {
	if unread == nil {
		deal = dealOf(draft, now)
		deal.Rung = deal.Ring()
		return deal, "Oferta enviada"
	}
	deal = draft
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
		return []telegram.Button{nav(makeBid, pressBid)}
	}
	return dealRow(link.Deal)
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
