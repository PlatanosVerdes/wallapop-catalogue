package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const bikeLink = "https://es.wallapop.com/item/bici-1"

func inEuros(amount float64) wallapop.Price { return wallapop.Price{Amount: amount, Currency: "EUR"} }

// forSale is a conversation about somebody else's bike.
func forSale() wallapop.Conversation {
	return wallapop.Conversation{ID: "b", SelfID: "me", BuyerID: "me", ItemID: "bike", With: "Gema", Item: "Bici", ItemSlug: "bici-1", Price: inEuros(10)}
}

func (d *desk) sells(price float64) {
	for _, s := range d.shops {
		s.listing = map[string]wallapop.Listing{"bici-1": {Item: wallapop.Item{ID: "bike", Title: "Bici", Slug: "bici-1", Price: inEuros(price)}, SellerID: "gema"}}
		s.mu.Lock()
		s.terms = map[string]wallapop.Terms{"bike": {Price: inEuros(price), CanOffer: true}}
		s.mu.Unlock()
	}
}

func buying(t *testing.T, dir string, p *phone) *desk {
	t.Helper()
	d := openDesk(t, dir, p)
	d.sells(10)
	return d
}

// bids writes a price in the prompt a card opens, and answers what comes of it.
func (d *desk) bids(t *testing.T, card int64, price string) shown {
	t.Helper()
	button := makeBid
	if m := d.phone.message(card); !m.has(button) {
		button = "Otr"
	}
	d.tap(t, card, button)
	ask := d.phone.last(t)
	if !ask.asks {
		t.Fatalf("it did not ask for a price: %+v, %s", ask, d.phone.toast())
	}
	d.reply(500+ask.id, ask.id, price)
	return d.phone.last(t)
}

func withSeller(t *testing.T, dir string, p *phone) (*desk, shown) {
	t.Helper()
	d := buying(t, dir, p)
	return d, d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: forSale(), Messages: texts("Hola")})
}

func (d *desk) made() (made []wallapop.Offer) {
	d.shops[1].mu.Lock()
	defer d.shops[1].mu.Unlock()
	for _, o := range d.shops[1].offers {
		made = append(made, o)
	}
	return made
}

func (d *desk) sellerSays(t *testing.T, id, text string, change func(*wallapop.Offer)) {
	t.Helper()
	if change != nil {
		d.shops[1].changeOffer(id, change)
	}
	d.offerNotice(t, forSale(), wallapop.ChatMessage{ID: text, Kind: "delivery_generic", Text: text, OfferURL: "https://wallapop.com/app/chat/offer/" + id})
}

func TestAnOfferFromAConversation(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	if len(d.shops[1].asked) != 0 {
		t.Errorf("telling a message read %v", d.shops[1].asked)
	}
	ask := d.bids(t, talk.id, "7")
	wants(t, ask.text, "¿Ofrecer <b>7 €</b> de 10 €?\nBici\nGema, desde south")
	d.expectChat(t, 2, 500+talk.id+1)
	d.expectDone(t)

	yes := ask.button(t, "Sí")
	d.press(ask.id, yes)
	d.press(ask.id, yes)
	d.lanes.Wait()
	d.expectDone(t, "bid bike 7 €")
	card := d.phone.message(ask.id)
	wants(t, card.text, "⏳ <b>Oferta enviada</b>\nBici\n<b>7 €</b> de 10 €\nGema (vende), desde south")
	expectButtons(t, card, false, false, false)

	// The chat then says what the owner already knows.
	id := d.made()[0].ID
	d.sellerSays(t, id, "Has enviado tu oferta", nil)
	d.offerNotice(t, forSale(), wallapop.ChatMessage{ID: "m", Mine: true, Kind: "delivery_generic", Text: "Oferta enviada", OfferURL: "https://wallapop.com/app/chat/offer/" + id})
	wants(t, d.phone.message(ask.id).text, "⏳ <b>Oferta enviada</b>")
	d.expectChat(t, 2, 500+talk.id+1)
	if link, _ := d.book.Offer("south", id); !strings.HasSuffix(link.URL, id) {
		t.Errorf("the card opens %q", link.URL)
	}
}

func TestAnOfferIsNotMadeWithoutAYes(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	for price, want := range map[string]string{
		"6,99": "6,99 € es menos del mínimo, 7 €", "10": "10 € no es menos de lo que pide, 10 €", "12": "no es menos", "0": "es menos del mínimo", "<x>": "«&lt;x&gt;» no es un precio", "": "no es un precio",
	} {
		d.bids(t, talk.id, price)
		m := d.phone.message(talk.id)
		wants(t, m.text, want, "No he enviado nada")
		if m.has("Sí") {
			t.Errorf("%q can be offered", price)
		}
		d.tap(t, talk.id, "Volver")
	}
	ask := d.bids(t, talk.id, "8,50")
	yes := ask.button(t, "Sí")
	d.hit(ask.id, pressBidYes+" forged")
	wants(t, d.phone.toast(), "ya no vale")
	d.tap(t, d.bids(t, talk.id, "9").id, "Volver")
	d.hit(ask.id, "nobid")
	d.hit(ask.id, yes)
	d.expectDone(t)
	wants(t, d.phone.last(t).text, "Hola")
	if n := d.phone.count(); n != 1 {
		t.Errorf("%d messages are left: %+v", n, d.phone.alive())
	}
}

func TestTheYesOfAnOfferDoesNotCountAtFirst(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	now := time.Now()
	d.readFirst = time.Second
	d.now, d.l.Now = func() time.Time { return now }, func() time.Time { return now }
	ask := d.bids(t, talk.id, "7")
	d.tap(t, ask.id, "Sí")
	wants(t, d.phone.toast(), readItFirst)
	now = now.Add(time.Second)
	d.sells(9)
	d.tap(t, ask.id, "Sí")
	wants(t, d.phone.toast(), newPrice)
	d.tap(t, ask.id, "Sí")
	wants(t, d.phone.toast(), readItFirst)
	d.expectDone(t)
	now = now.Add(time.Second)
	d.tap(t, ask.id, "Sí")
	d.expectDone(t, "bid bike 7 €")
}

func TestAListingIsReadAgainBeforeAnOffer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*desk)
		toast  string
		text   string
	}{
		"dearer":             {func(d *desk) { d.sells(10.5) }, newPrice, "¿Ofrecer <b>8 €</b> de 10,50 €?"},
		"now too low":        {func(d *desk) { d.sells(20) }, newPrice, "8 € es menos del mínimo, 14 €"},
		"now less than it":   {func(d *desk) { d.sells(8) }, newPrice, "8 € no es menos de lo que pide, 8 €"},
		"no offers any more": {func(d *desk) { d.shops[1].terms = nil }, noOffers, "¿Ofrecer"},
		"one is open": {func(d *desk) {
			d.shops[1].terms = map[string]wallapop.Terms{"bike": {Price: inEuros(10), HasOffer: true}}
		}, hasOffer, "¿Ofrecer"},
		"gone":      {func(d *desk) { d.shops[1].fail["terms"] = wallapop.ErrNotFound }, noListing, "¿Ofrecer"},
		"a failure": {func(d *desk) { d.shops[1].fail["terms"] = errors.New("answered 500") }, unreadTerms, "¿Ofrecer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, talk := withSeller(t, t.TempDir(), &phone{})
			ask := d.bids(t, talk.id, "8")
			yes := ask.button(t, "Sí")
			tc.change(d)
			d.hit(ask.id, yes)
			wants(t, d.phone.toast(), tc.toast)
			wants(t, d.phone.message(ask.id).text, tc.text)
			d.expectDone(t)
		})
	}
}

func TestAnOfferThatFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail                error
		lands, deaf, unread bool
		want                string
		again               bool
	}{
		"refused":               {fail: errors.New("answered <409>"), want: "⚠️ <b>Wallapop no la ha enviado</b>\nBici\n<b>7 €</b> de 10 €\nGema (vende), desde south\nAnswered &lt;409&gt;", again: true},
		"refused but there":     {fail: errors.New("answered 409"), lands: true, want: "⏳ <b>Oferta enviada</b>"},
		"in doubt":              {fail: wallapop.ErrOutcomeUnknown, want: "❓ <b>No sé si ha llegado</b>"},
		"in doubt but there":    {fail: wallapop.ErrOutcomeUnknown, lands: true, want: "⏳ <b>Oferta enviada</b>"},
		"taken but not shown":   {deaf: true, want: "no he podido ver cómo ha quedado"},
		"taken and then unread": {unread: true, want: "no he podido ver cómo ha quedado"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, talk := withSeller(t, t.TempDir(), &phone{})
			s := d.shops[1]
			s.fail["bid"], s.lands, s.deaf = tc.fail, tc.lands, tc.deaf
			ask := d.bids(t, talk.id, "7")
			if tc.unread {
				s.fail["offer"] = errors.New("answered 502")
			}
			yes := ask.button(t, "Sí")
			d.hit(ask.id, yes)
			d.hit(ask.id, yes)
			card := d.phone.message(ask.id)
			wants(t, card.text, tc.want)
			d.expectDone(t, "bid bike 7 €")
			if card.has("Otra oferta") != tc.again {
				t.Errorf("the buttons are %+v", card.keys)
			}
		})
	}
}

// made7 makes an offer of 7 € from a conversation, and answers its card and id.
func (d *desk) made7(t *testing.T, talk shown) (card int64, id string) {
	t.Helper()
	ask := d.bids(t, talk.id, "7")
	d.tap(t, ask.id, "Sí")
	made := d.made()
	if len(made) != 1 {
		t.Fatalf("there are %d offers, %s", len(made), d.phone.toast())
	}
	return ask.id, made[0].ID
}

func TestWhatTheSellerAnswersToAnOffer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change                   func(*wallapop.Offer)
		want                     string
		accept, counter, decline bool
		buy, again, sameCard     bool
	}{
		"accepted": {change: func(o *wallapop.Offer) { o.Status = "Oferta aceptada" }, want: "✅ <b>Oferta aceptada</b>\nBici\n<b>7 €</b> de 10 €\nGema (vende), desde south\nTienes 24 h para comprar", buy: true},
		"rejected": {change: func(o *wallapop.Offer) { o.Status = "Oferta rechazada" }, want: "❌ <b>Oferta rechazada</b>", again: true},
		"expired":  {change: func(o *wallapop.Offer) { o.Status = "Oferta caducada" }, want: "⌛ <b>Oferta caducada</b>", again: true, sameCard: true},
		"a counter-offer": {change: func(o *wallapop.Offer) {
			o.Price, o.Status, o.Accept, o.Decline, o.Counter = inEuros(9), "", true, true, true
		}, want: "💶 <b>Nueva contraoferta</b>\nBici\n<b>9 €</b> de 10 €", accept: true, counter: true, decline: true},
		"a counter-offer that can only be rejected": {change: func(o *wallapop.Offer) {
			o.Price, o.Status, o.Decline = inEuros(9), "", true
		}, want: "💶 <b>Nueva contraoferta</b>\nBici\n<b>9 €</b> de 10 €", decline: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, talk := withSeller(t, t.TempDir(), &phone{})
			card, id := d.made7(t, talk)
			d.sellerSays(t, id, "Novedades", tc.change)
			m := d.phone.last(t)
			wants(t, m.text, tc.want, "Gema (vende)")
			if (m.id == card) != tc.sameCard {
				t.Errorf("it rang: %v", m.id != card)
			}
			if m.has("Aceptar") != tc.accept || m.has("Proponer") != tc.counter || m.has("Rechazar") != tc.decline {
				t.Errorf("the answers are %+v", m.keys)
			}
			if m.has("Comprar") != tc.buy || m.has("Otra oferta") != tc.again {
				t.Errorf("the buttons are %+v", m.keys)
			}
		})
	}
}

func TestAnsweringACounterOfferAsABuyer(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	_, id := d.made7(t, talk)
	d.sellerSays(t, id, "Contraoferta", func(o *wallapop.Offer) {
		o.Price, o.Status, o.Accept, o.Decline, o.Counter = inEuros(9), "", true, true, true
	})
	m := d.phone.last(t)
	wants(t, d.tap(t, m.id, "Aceptar").text, "Tendrás 24 h para comprar")
	d.tap(t, m.id, "Volver")
	wants(t, d.proposes(t, m.id, 900, "9").text, "9 € no es menos de lo que propone")
	d.tap(t, m.id, "Volver")
	wants(t, d.proposes(t, m.id, 901, "6").text, "6 € es menos del mínimo, 7 €")
	d.tap(t, m.id, "Volver")
	ask := d.proposes(t, m.id, 902, "8")
	wants(t, ask.text, "¿Proponer <b>8 €</b>? Propone 9 €")
	d.tap(t, ask.id, "Sí")
	d.expectDone(t, "bid bike 7 €", "counter "+id+" 8 €")
}

func TestAnOfferCutShortByAStop(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{"before it got there": false, "after it got there": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, p := t.TempDir(), &phone{}
			d, talk := withSeller(t, dir, p)
			ask := d.bids(t, talk.id, "7")
			yes := ask.button(t, "Sí")
			var saved []byte
			d.shops[1].onAnswer = func() { saved, _ = os.ReadFile(filepath.Join(dir, "chat.json")) }
			d.hit(ask.id, yes)
			offer := d.made()[0]
			if !strings.Contains(string(saved), offer.ID) {
				t.Fatalf("the id was not on disk before the call:\n%s", saved)
			}
			if err := os.WriteFile(filepath.Join(dir, "chat.json"), saved, 0o600); err != nil {
				t.Fatal(err)
			}

			d = buying(t, dir, p)
			if landed {
				d.shops[1].offers = map[string]wallapop.Offer{offer.ID: offer}
			}
			d.settleUnfinished()
			d.tellPending(t.Context())
			d.lanes.Wait()
			d.hit(ask.id, yes)
			told, _ := d.book.Offer("south", offer.ID)
			if !landed {
				wants(t, p.message(told.Message).text, "Me he reiniciado mientras ofrecías", "Compruébalo en Wallapop")
			}
			for range unreadTries {
				d.tellDeals(t.Context(), d.accounts.List()[1])
				d.lanes.Wait()
			}
			told, _ = d.book.Offer("south", offer.ID)
			if got := strings.Contains(p.message(told.Message).text, "Oferta enviada"); got != landed {
				t.Errorf("it says %q", p.message(told.Message).text)
			}
			d.expectDone(t)
		})
	}
}

func TestAnOfferThatCannotBeSavedIsNotMade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d, talk := withSeller(t, dir, &phone{})
	yes := d.bids(t, talk.id, "7")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	d.hit(yes.id, yes.button(t, "Sí"))
	wants(t, d.phone.toast(), "No lo puedo guardar")
	d.expectDone(t)
}

func TestAPastedListing(t *testing.T) {
	t.Parallel()
	d := buying(t, t.TempDir(), &phone{})
	d.write(1, 0, "Mira esto: "+bikeLink, time.Now())
	d.lanes.Wait()
	m := d.phone.last(t)
	wants(t, m.text, "<b>Bici</b>, 10 €")
	d.tap(t, m.id, "Ofrecer con south")
	ask := d.phone.last(t)
	wants(t, ask.text, "¿Cuánto ofreces? Pide 10 €, mínimo 7 €\nBici\nDesde south")
	d.reply(2, ask.id, "7")
	wants(t, d.phone.message(m.id).text, "¿Ofrecer <b>7 €</b> de 10 €?\nBici\nDesde south")
	d.tap(t, m.id, "Sí")
	d.expectDone(t, "bid bike 7 €")
	card := d.phone.message(m.id)
	wants(t, card.text, "Oferta enviada")
	if d.phone.empty != 0 {
		t.Errorf("%d messages without text", d.phone.empty)
	}
	if card.has("Responder") || card.has("Chat") {
		t.Errorf("there is no conversation, and it has %+v", card.keys)
	}

	// The first notice of the conversation gives it to the card.
	id := d.made()[0].ID
	d.sellerSays(t, id, "Gema ha rechazado tu oferta", func(o *wallapop.Offer) { o.Status = "Oferta rechazada" })
	card = d.phone.last(t)
	wants(t, card.text, "❌ <b>Oferta rechazada</b>", "Gema (vende)")
	if !card.has("Responder") {
		t.Errorf("the card has %+v", card.keys)
	}
}

func TestWhoCanOfferForAPastedListing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(*desk)
		want    string
		buttons []string
		not     []string
	}{
		"both":                     {func(*desk) {}, "10 €", []string{"Ofrecer con north", "Ofrecer con south"}, nil},
		"one of them sells":        {func(d *desk) { d.shops[0].items = append(d.shops[0].items, wallapop.Item{ID: "bike"}) }, "10 €", []string{"Ofrecer con south"}, []string{"Ofrecer con north"}},
		"its owner cannot be told": {func(d *desk) { d.shops[0].fail["items"] = errors.New("answered 502") }, "⚠️ <b>north</b>", []string{"Ofrecer con south"}, []string{"Ofrecer con north"}},
		"no offers":                {func(d *desk) { d.shops[0].terms, d.shops[1].terms = nil, nil }, noOffers, nil, []string{"Ofrecer con north", "Ofrecer con south"}},
		"one is open": {func(d *desk) {
			d.shops[1].terms = map[string]wallapop.Terms{"bike": {Price: inEuros(10), HasOffer: true}}
		}, "<b>south</b> ya tiene una oferta por este anuncio", []string{"Ofrecer con north"}, []string{"Ofrecer con south"}},
		"a deleted one": {func(d *desk) { d.shops[0].listing, d.shops[1].listing = nil, nil }, noListing, nil, []string{"Ofrecer con north", "Ofrecer con south"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := buying(t, t.TempDir(), &phone{})
			tc.change(d)
			d.write(1, 0, bikeLink, time.Now())
			d.lanes.Wait()
			m := d.phone.last(t)
			wants(t, m.text, tc.want)
			for _, label := range tc.buttons {
				if !m.has(label) {
					t.Errorf("%q is missing in %+v", label, m.keys)
				}
			}
			for _, label := range tc.not {
				if m.has(label) {
					t.Errorf("%q is in %+v", label, m.keys)
				}
			}
		})
	}
}

func TestALinkInAReplyIsStillAReply(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	d.tap(t, talk.id, "Responder")
	ask := d.phone.last(t)
	d.reply(1, ask.id, bikeLink)
	d.expectDone(t, "send b: "+bikeLink)
	d.tap(t, d.phone.last(t).id, "Responder")
	d.write(2, 0, bikeLink, time.Now())
	d.lanes.Wait()
	wants(t, d.phone.last(t).text, "¿Para quién es?")
	if n := len(d.shops[0].asked) + len(d.shops[1].asked); n != 0 {
		t.Errorf("%d listings were read", n)
	}
}

func TestAnOfferFromTheMenu(t *testing.T) {
	t.Parallel()
	d := buying(t, t.TempDir(), &phone{})
	d.shops[1].talks = []wallapop.Conversation{forSale()}
	id, _ := d.menu(t)
	d.through(t, id, "Mensajes", "Gema", makeBid)
	d.reply(1, d.phone.last(t).id, "7")
	ask := d.phone.last(t)
	wants(t, ask.text, "¿Ofrecer <b>7 €</b> de 10 €?", "Gema, desde south")
	d.tap(t, ask.id, "Sí")
	d.expectDone(t, "bid bike 7 €")
	if len(d.shops[0].asked) != 0 {
		t.Error("it read the listing with the other account")
	}
}

func TestAPriceWrittenTwiceIsOneOffer(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	d.tap(t, talk.id, makeBid)
	prompt := d.phone.last(t).id
	d.reply(1, prompt, "7")
	d.reply(2, prompt, "8")
	ask := d.phone.last(t)
	wants(t, ask.text, "¿Ofrecer <b>8 €</b>")
	d.tap(t, ask.id, "Sí")
	d.reply(3, prompt, "9")
	d.expectDone(t, "bid bike 8 €")
	d.expectChat(t, 2, 1, 2)
}

func (d *desk) retries(t *testing.T, times int) {
	t.Helper()
	for range times {
		d.tellDeals(t.Context(), d.at(1))
		d.lanes.Wait()
	}
}

func TestAnOfferInDoubtHoldsTheNextOne(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	d.shops[1].fail["bid"] = wallapop.ErrOutcomeUnknown
	d.tap(t, d.bids(t, talk.id, "7").id, "Sí")
	d.shops[1].fail["offer"] = errors.New("answered 502")
	d.retries(t, 2*unreadTries)
	const doubt = "No sé si ha llegado la anterior"
	d.tap(t, talk.id, makeBid)
	wants(t, d.phone.toast(), doubt)

	delete(d.shops[1].fail, "offer")
	d.retries(t, unreadTries-1)
	d.tap(t, talk.id, makeBid)
	d.tap(t, talk.id, makeBid)
	if d.phone.last(t).asks {
		t.Error("looking counted as not finding it")
	}
	d.retries(t, 1)
	d.tap(t, talk.id, makeBid)
	if !d.phone.last(t).asks {
		t.Errorf("it is not there and it still says %q", d.phone.toast())
	}
}

func TestAWrongPriceIsForgottenOnceAnOfferIsMade(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	d.tap(t, talk.id, makeBid)
	prompt := d.phone.last(t).id
	d.reply(1, prompt, "2")
	wants(t, d.phone.message(talk.id).text, "No he enviado nada")
	d.tap(t, talk.id, "Otro precio")
	wants(t, d.phone.message(talk.id).text, "Hola")
	d.reply(2, d.phone.last(t).id, "3")
	d.reply(3, prompt, "7")
	d.tap(t, d.phone.last(t).id, "Sí")
	d.expectDone(t, "bid bike 7 €")
	if m := d.phone.message(talk.id); !strings.Contains(m.text, "Hola") {
		t.Errorf("the conversation is left with %q", m.text)
	}
}

func TestOneOfferAtATimeForAListing(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	first, second := d.bids(t, talk.id, "7"), d.bids(t, talk.id, "8")
	d.tap(t, first.id, "Sí")
	d.tap(t, second.id, "Sí")
	d.expectDone(t, "bid bike 7 €")
	wants(t, d.phone.toast(), "Ya tienes una oferta por este anuncio")

	d.shops[1].fail["offer"] = errors.New("answered 502")
	d.tap(t, talk.id, makeBid)
	wants(t, d.phone.toast(), "Ya tienes una oferta por este anuncio")
	delete(d.shops[1].fail, "offer")

	// It ended without any notice.
	d.shops[1].changeOffer(d.made()[0].ID, func(o *wallapop.Offer) { o.Status = "Oferta caducada" })
	d.tap(t, second.id, "Sí")
	d.expectDone(t, "bid bike 7 €", "bid bike 8 €")
}

func TestALatePriceLeavesTheCardInDoubt(t *testing.T) {
	t.Parallel()
	d := buying(t, t.TempDir(), &phone{})
	d.write(1, 0, bikeLink, time.Now())
	d.lanes.Wait()
	card := d.phone.last(t).id
	d.tap(t, card, "Ofrecer con south")
	late := d.phone.last(t).id
	d.tap(t, card, makeBid)
	d.reply(2, d.phone.last(t).id, "7")
	d.shops[1].fail["bid"] = wallapop.ErrOutcomeUnknown
	d.tap(t, card, "Sí")
	d.reply(3, late, "8")
	wants(t, d.phone.message(card).text, "❓ <b>No sé si ha llegado</b>")
	d.tap(t, d.phone.last(t).id, "Sí")
	wants(t, d.phone.toast(), "No sé si ha llegado la anterior")
	d.expectDone(t, "bid bike 7 €")
}

func TestABuyersCardAfterGoingBackAVersion(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d, talk := withSeller(t, dir, p)
	card, id := d.made7(t, talk)
	offers := d.shops[1].offers
	path := filepath.Join(dir, "chat.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The older version does not know the field and drops it.
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), `"buying":true,`, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	d = buying(t, dir, p)
	d.shops[1].offers = offers
	d.redraw(t.Context(), card)
	wants(t, p.message(card).text, "⏳ <b>Oferta enviada</b>")
	d.shops[1].changeOffer(id, func(o *wallapop.Offer) { o.Price, o.Status, o.Accept = inEuros(9), "", true })
	d.recheckOffer(t.Context(), d.at(1), card)
	wants(t, p.message(card).text, "💶 <b>Nueva contraoferta</b>\nBici\n<b>9 €</b> de 10 €")
	wants(t, d.tap(t, card, "Aceptar").text, "Tendrás 24 h")
}

func TestVolverKeepsAnAnswerNotSent(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	ask := d.bids(t, talk.id, "7")
	back := ask.button(t, "Volver")
	d.shops[1].fail["send"] = errors.New("answered 500")
	d.reply(1, ask.id, "Sigue disponible?")
	d.hit(ask.id, back)
	found := false
	for _, m := range d.phone.alive() {
		found = found || (strings.Contains(m.text, "Sigue disponible?") && m.has("Reintentar"))
	}
	if !found {
		t.Errorf("the answer is lost: %+v", d.phone.alive())
	}
}

func TestSeveralListingsPastedAtOnce(t *testing.T) {
	t.Parallel()
	d := buying(t, t.TempDir(), &phone{})
	d.write(1, 0, bikeLink+"\nhttps://wallapop.com/item/mesa-2", time.Now())
	d.lanes.Wait()
	if m := d.phone.last(t); m.text != "Solo un enlace cada vez" {
		t.Errorf("it says %q", m.text)
	}
	d.write(2, 0, bikeLink+" "+bikeLink, time.Now())
	d.lanes.Wait()
	wants(t, d.phone.last(t).text, "<b>Bici</b>, 10 €")
}

func TestAHiddenAccountDoesNotOffer(t *testing.T) {
	t.Parallel()
	d := buying(t, t.TempDir(), &phone{})
	paste := func() shown {
		d.write(1, 0, bikeLink, time.Now())
		d.lanes.Wait()
		return d.phone.last(t)
	}
	before := paste()
	d.turn(t, 1, settings.Shown, false)
	d.tap(t, before.id, "Ofrecer con south")
	if m := paste(); m.has("Ofrecer con south") || !m.has("Ofrecer con north") {
		t.Errorf("it offers %+v", m.keys)
	}
	d.turn(t, 0, settings.Shown, false)
	wants(t, paste().text, "Tus cuentas están ocultas")
	for _, m := range d.phone.alive() {
		if m.asks {
			t.Error("a hidden account was asked for a price")
		}
	}
}

func TestTheOffersMadeByAHiddenAccountDoNotRing(t *testing.T) {
	t.Parallel()
	d, talk := withSeller(t, t.TempDir(), &phone{})
	card, id := d.made7(t, talk)
	d.cfg.InboxEvery = time.Minute
	w := newWatchers(d.cfg, d.botState).build(d.at(1))
	round := func(messages ...wallapop.ChatMessage) {
		t.Helper()
		chat := forSale()
		chat.Messages = messages
		d.shops[1].talks = []wallapop.Conversation{chat}
		if err := w.Round(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.lanes.Wait()
	}
	old := time.Now().Add(-time.Minute)
	round(said("0", old, ""))
	d.turn(t, 1, settings.Shown, false)
	d.shops[1].changeOffer(id, func(o *wallapop.Offer) { o.Status = "Oferta rechazada" })
	round(said("1", old.Add(time.Second), id), said("0", old, ""))
	if m := d.phone.last(t); m.id != card {
		t.Errorf("it rang: %+v", m)
	}
	wants(t, d.phone.message(card).text, "❌ <b>Oferta rechazada</b>")
}

func TestTheSellerIsNamedWhenKnown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ seller, want string }{"known": {"gema", "Gema, desde south"}, "unknown": {"other", "\nDesde south"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := buying(t, t.TempDir(), &phone{})
			d.shops[1].talks = []wallapop.Conversation{{ID: "x", With: "Gema", WithID: tc.seller, ItemID: "table", Item: "Mesa", Mine: true}}
			d.write(1, 0, bikeLink, time.Now())
			d.lanes.Wait()
			card := d.phone.last(t).id
			d.tap(t, card, "Ofrecer con south")
			d.reply(2, d.phone.last(t).id, "7")
			wants(t, d.phone.message(card).text, "¿Ofrecer", tc.want)
		})
	}
}
