package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// The menu is one message, edited in place while moving around it. A command replaces it with a
// fresh one at the bottom.
const (
	viewHome = "home"
	// viewState and viewPass are of up to v2026.12.28.5.
	viewState = "state"
	viewPass  = "pass"
	viewRenew = "renew"
	// viewAccount takes after the account a page, or fromListing and the listing whose page it is.
	viewAccount = "a:"
	viewReload  = "u:" // account
	viewItem    = "i:" // account:listing
	viewRevive  = "r:" // account:listing

	fromListing = "@"
	// listedFor is how long a list is good enough to open an account with.
	listedFor = time.Minute
)

var loadingPanel = panel{text: isWaiting + "Cargando…"}

// fresh deletes the person's message and the old panel, and sends the panel anew at the bottom.
func (b *botState) fresh(ctx context.Context, chat string, theirs int64, p panel) (int64, error) {
	b.leaveMenuPrompt(ctx)
	b.lanes.Do(laneTidy, func() { b.sweep(ctx, time.Now()) })
	bot := b.bot.To(chat)
	_ = bot.Delete(ctx, theirs)
	old := b.panelID()
	b.stopWaiting(old)
	_ = bot.Delete(ctx, old)
	id, err := b.post(ctx, chat, 0, p)
	if err != nil {
		return 0, err
	}
	b.setPanelID(id)
	return id, nil
}

func (b *botState) show(ctx context.Context, chat string, message int64, p panel) error {
	if message != 0 {
		b.stopWaiting(message)
		if err := b.edit(ctx, chat, message, p); !errors.Is(err, telegram.ErrGone) {
			return err
		}
	}
	_, err := b.fresh(ctx, chat, 0, p)
	return err
}

func (b *botState) startWaiting(message int64) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waits++
	b.awaited[message] = b.waits
	return b.waits
}

func (b *botState) stopWaiting(message int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.awaited, message)
}

func (b *botState) stillWaiting(message int64, wait uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.awaited[message] == wait
}

// showLater shows what takes long to know, unless that message shows another screen by then.
func (b *botState) showLater(ctx context.Context, lane, chat string, message int64, know func() panel) {
	wait := b.startWaiting(message)
	b.lanes.Do(lane, func() {
		p := know()
		if !b.stillWaiting(message, wait) {
			return
		}
		if err := b.show(context.WithoutCancel(ctx), chat, message, p); err != nil {
			b.log.Error("could not show a screen", "lane", lane, "err", err)
		}
	})
}

func (b *botState) panelFile() string { return filepath.Join(b.cfg.DataDir, "panel.json") }

// The id is kept on disk so a restart does not leave the old panel behind.
func (b *botState) panelID() int64 {
	var id int64
	if raw, err := os.ReadFile(b.panelFile()); err == nil {
		_ = json.Unmarshal(raw, &id)
	}
	return id
}

func (b *botState) setPanelID(id int64) {
	if err := os.WriteFile(b.panelFile(), []byte(strconv.FormatInt(id, 10)), 0o644); err != nil {
		b.log.Error("could not save the panel", "err", err)
	}
}

func (b *botState) onButton(ctx context.Context, press commands.Press) (string, *telegram.Keyboard, error) {
	b.sweep(ctx, time.Now())
	if b.tooSoon(press) {
		return readItFirst, nil, nil
	}
	if press.Message.MessageID == b.panelID() {
		b.leaveMenuPrompt(ctx)
	}
	notice, err := b.onPanel(ctx, press, press.Data)
	return notice, nil, err
}

func (b *botState) onPanel(ctx context.Context, press commands.Press, view string) (string, error) {
	message := press.Message.MessageID
	show := func(p panel) error { return b.show(ctx, press.Chat, message, p) }

	if fields := strings.Fields(view); len(fields) > 0 {
		switch fields[0] {
		case viewVacation:
			return b.onVacation(ctx, press, fields[1:])
		case viewSettings:
			return b.onSettings(ctx, press, fields[1:])
		case viewBuy:
			return b.onBuy(ctx, press, fields[1:])
		case viewLoose:
			return b.onLoose(ctx, press, fields[1:])
		case viewRead:
			notice := oldButton
			if len(fields) == 2 {
				notice = b.markRead(fields[1])
			}
			return notice, show(b.talksPanel(ctx, 0, false))
		case viewTalks:
			if len(fields) == 1 {
				return "", show(b.talksPanel(ctx, 0, false))
			}
			page, _ := strconv.Atoi(fields[1])
			return "", show(b.talksPage(ctx, page, len(fields) > 2 && fields[2] == onlyWaiting))
		}
	}
	verb, rest := view, ""
	if at := strings.IndexByte(view, ':'); at >= 0 {
		verb, rest = view[:at+1], view[at+1:]
	}
	index, id, _ := strings.Cut(rest, ":")
	a, ok := b.accountAt(index)
	if strings.HasSuffix(verb, ":") {
		if !ok {
			return oldButton, show(b.homePanel(ctx))
		}
		done, ok := a.Use()
		if !ok {
			return accountGone, show(b.homePanel(ctx))
		}
		defer done()
	}

	var err error
	switch verb {
	case viewPick, viewPickPage, viewTick, viewDeleteAsk, viewDeleteYes:
		return b.onSelection(ctx, press, verb, a, id)
	case viewList:
		return "", show(b.talksPanel(ctx, 0, false))
	case viewTalk, viewWrite, viewBid:
		talks, err := b.talks(ctx, a)
		if err != nil {
			return "", show(b.errorPanel(a, err, view))
		}
		ref, page := pageOf(id)
		chat, ok := findTalk(talks, ref)
		if !ok {
			return "Esa conversación ya no está entre las últimas", show(b.talksPanel(ctx, 0, false))
		}
		switch verb {
		case viewWrite:
			return "", b.ask(ctx, a, chat, 0)
		case viewBid:
			defer b.lockDeals(a)()
			return b.startBid(ctx, a, inbox.Link{Account: a.Name, Chat: chat, Buy: true})
		}
		return "", show(b.talkPanel(a, chat, page, time.Now()))
	case viewHome:
		return "", show(b.homePanel(ctx))
	case viewState:
		return "", show(b.settingsHome(ctx))
	case viewPass, viewRenew:
		kind := byHand
		if verb == viewRenew {
			kind = daily
		}
		err := b.startPass(ctx, press.Chat, kind, func(p panel) (int64, error) { return message, show(p) })
		if errors.Is(err, errPassRunning) {
			return err.Error(), nil
		}
		return "", err
	case viewAccount, viewReload:
		items, at := b.listed(a)
		if at.IsZero() || verb == viewReload || (id == "" && time.Since(at) > listedFor) {
			if err := show(loadingPanel); err != nil {
				return "", err
			}
			if items, err = b.load(ctx, a); err != nil {
				return "", show(b.errorPanel(a, err, reloadView(a)))
			}
		}
		if from, ok := strings.CutPrefix(id, fromListing); ok {
			return "", show(b.accountPanelAt(a, items, from))
		}
		page, _ := strconv.Atoi(id)
		return "", show(b.accountPanel(a, items, page))
	case viewItem, viewRevive, viewReserve, viewUnreserve, viewActivate, viewActivateYes, viewDeleteOne, viewLetGo:
		items, at := b.listed(a)
		if at.IsZero() {
			if items, err = b.load(ctx, a); err != nil {
				return "", show(b.errorPanel(a, err, reloadView(a)))
			}
		}
		item, ok := find(items, id)
		if !ok {
			return "Ese anuncio ya no está", show(b.accountPanel(a, items, 0))
		}
		switch verb {
		case viewItem:
			return "", show(itemPanel(a, item, b.letGo(a)[id], b.itemActions(ctx, a, id)))
		case viewActivate:
			return "", show(b.confirmActivate(a, item))
		case viewActivateYes:
			if !b.takeYes(press) {
				return alreadyYes, nil
			}
			notice, p := b.activate(ctx, a, item)
			return notice, show(p)
		case viewDeleteOne:
			return b.askDeleteOne(a, item, show)
		case viewLetGo:
			if err := a.LetGo.Set(id, true); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			return "No se renovará", show(itemPanel(a, item, true, nil))
		}
		if verb == viewReserve || verb == viewUnreserve {
			if err := b.reserve(ctx, a, id, verb == viewReserve); err != nil {
				return "", show(b.errorPanel(a, err, reloadView(a)))
			}
			notice := "Reserva quitada"
			if verb == viewReserve {
				notice = "Reservado"
			}
			if items, err = b.load(ctx, a); err != nil {
				return notice, show(b.notReloaded(a, item, notice, err))
			}
			if item, ok = find(items, id); !ok {
				return "Ese anuncio ya no está", show(b.accountPanel(a, items, 0))
			}
			return notice, show(itemPanel(a, item, b.letGo(a)[id], nil))
		}
		undone := b.letGo(a)[id]
		if !undone && !item.NeedsReactivation() {
			return willRenew(a), show(itemPanel(a, item, false, nil))
		}
		if undone {
			// The list may be older than its expiry.
			if items, err = b.load(ctx, a); err != nil {
				return "", show(b.errorPanel(a, err, reloadView(a)))
			}
			if item, ok = find(items, id); !ok {
				return "Ese anuncio ya no está", show(b.accountPanel(a, items, 0))
			}
			if err := a.LetGo.Set(id, false); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			if !item.NeedsReactivation() {
				return willRenew(a), show(itemPanel(a, item, false, nil))
			}
		}
		if err := b.revive(ctx, a, id); err != nil {
			return "", show(b.errorPanel(a, err, reloadView(a)))
		}
		notice := "Renovado"
		if undone && !renews(a) {
			notice += ", pero tienes Renovar apagado"
		}
		if items, err = b.load(ctx, a); err != nil {
			return notice, show(b.notReloaded(a, item, notice, err))
		}
		return notice, show(b.accountPanelAt(a, items, id))
	}
	return b.onNotice(ctx, press, verb)
}

// listing is what an account had at a moment.
type listing struct {
	items []wallapop.Item
	at    time.Time
}

// listed answers a zero time when nothing is known.
func (b *botState) listed(a *account.Account) ([]wallapop.Item, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.items[a].items, b.items[a].at
}

// shop does not wait for a pass, which can take half an hour: the session is safe to share.
func (b *botState) shop(ctx context.Context, a *account.Account) (shop, error) {
	if b.open != nil {
		return b.open(ctx, a)
	}
	client, err := openClient(ctx, b.cfg, a, b.log)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (b *botState) load(ctx context.Context, a *account.Account) ([]wallapop.Item, error) {
	items, err := bounded(ctx, b, a, readLimit, func(ctx context.Context) ([]wallapop.Item, error) {
		shop, err := b.shop(ctx, a)
		if err != nil {
			return nil, err
		}
		return shop.MyItems(ctx)
	})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items[a] = listing{items, time.Now()}
	return items, nil
}

func (b *botState) revive(ctx context.Context, a *account.Account, id string) error {
	shop, err := b.shop(ctx, a)
	if err != nil {
		return err
	}
	return shop.Reactivate(ctx, id)
}

func find(items []wallapop.Item, id string) (wallapop.Item, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return wallapop.Item{}, false
}

// label is empty with a single account, which nobody has to tell apart.
func (b *botState) label(a *account.Account) string {
	if !b.accounts.Several() {
		return ""
	}
	return b.accounts.Label(a)
}

const (
	signInAgain  = "⚠️ hay que volver a entrar"
	settingsGone = "⚠️ No puedo leer sus ajustes"
)

const menuTitle = "🐱 <b>Catapop</b>\n"

// homePanel leaves the holidays out when Wallapop does not answer in time.
func (b *botState) homePanel(ctx context.Context) panel {
	visible := b.visible()
	if len(visible) == 0 {
		p := b.hiddenPanel()
		p.text = menuTitle + p.text
		return p
	}
	var lines []string
	var accounts, away []telegram.Button
	renewable, locked := 0, false
	for _, read := range b.readVacations(ctx, visible, menuLimit) {
		a := read.account
		last, passed := reactivate.LoadResult(a.Dir)
		now := b.tally(a, last)
		rejected := b.rejected(a, last)
		if !rejected {
			renewable += now.renewable
		}
		line, problem := "sin revisar todavía", ""
		switch {
		case rejected:
			line, locked = signInAgain, true
		case last.Error != "" && now.all == 0:
			line = "⚠️ la última pasada falló"
		case passed || now.listed:
			line = now.String()
			if last.Error != "" {
				problem = "\n⚠️ La última pasada falló"
			}
		}
		line = named(b.label(a), line) + problem
		if _, err := a.Settings.Load(); err != nil {
			line += "\n" + settingsGone
		}
		if read.err != nil {
			b.log.Warn("could not read the holiday mode", "account", a.Name, "err", read.err)
		} else if read.now.On {
			line += "\n" + iconHolidays + sentence(untilLine(read.now))
			away = []telegram.Button{nav(iconHolidays+"Vacaciones", viewVacation)}
		}
		lines = append(lines, line)
		accounts = append(accounts, nav(b.label(a), fmt.Sprint(viewAccount, refOf(a.Name))))
	}
	settings := b.settingsButton()
	var renew []telegram.Button
	if renewable > 0 {
		renew = []telegram.Button{nav(iconRenew+"Renovar "+count(renewable, "caducado", "caducados"), viewRenew)}
	}
	if len(accounts) == 1 {
		accounts[0].Text = iconListings + "Anuncios"
	}
	switch {
	case locked:
		settings.Style = blue
	case renew != nil:
		renew[0].Style = blue
	case len(accounts) == 1:
		accounts[0].Style = blue
	}
	rows := append([][]telegram.Button{renew}, inPairs(accounts)...)
	rows = append(rows, []telegram.Button{nav(iconMessages+"Mensajes", viewTalks), settings}, away)
	return panel{text: menuTitle + strings.Join(lines, "\n"), keys: keyboard(rows...)}
}

// tally counts the listings of an account. Expired has all of them, and renewable those a pass would renew.
type tally struct {
	all, inactive, expired, renewable int
	// listed means that it comes from the list, and not from the last pass.
	listed bool
}

func (t tally) String() string {
	if t.all == 0 {
		return "sin anuncios"
	}
	line := count(t.all-t.inactive-t.expired, "anuncio activo", "anuncios activos")
	if t.expired > 0 {
		line += ", " + count(t.expired, "caducado", "caducados")
	}
	if t.inactive > 0 {
		line += ", " + count(t.inactive, "inactivo", "inactivos")
	}
	return line
}

func tallyOf(items []wallapop.Item, letGo map[string]bool) tally {
	t := tally{all: len(items), listed: true}
	for _, item := range items {
		switch {
		case item.Inactive():
			t.inactive++
		case item.NeedsReactivation():
			t.expired++
			if !letGo[item.ID] {
				t.renewable++
			}
		}
	}
	return t
}

// tally goes by the newest of the list and the last pass.
func (b *botState) tally(a *account.Account, last reactivate.Result) tally {
	letGo := a.LetGo.State()
	left := last.Expired - len(last.Reactivated)
	now := tally{all: last.Catalogue, inactive: last.Inactive, expired: left + last.LetGo, renewable: left}
	if items, at := b.listed(a); at.After(last.StartedAt.Add(last.Duration)) {
		now = tallyOf(items, letGo.IDs)
	}
	if letGo.Held || !renews(a) {
		now.renewable = 0
	}
	return now
}

func reloadView(a *account.Account) string { return fmt.Sprint(viewReload, refOf(a.Name)) }

// pageView is the page of an account with a listing.
func pageView(a *account.Account, item string) string {
	return fmt.Sprint(viewAccount, refOf(a.Name), ":", fromListing, item)
}

func itemView(a *account.Account, item string) string {
	return fmt.Sprint(viewItem, refOf(a.Name), ":", item)
}

func (b *botState) accountPanel(a *account.Account, items []wallapop.Item, page int) panel {
	letGo := b.letGo(a)
	at := pageOfList(len(items), page, perPage)
	var rows [][]telegram.Button
	for _, item := range inOrder(items, letGo)[at.from:at.to] {
		rows = append(rows, []telegram.Button{nav(itemLabel(item, letGo[item.ID]), itemView(a, item.ID))})
	}
	turns := at.turns(func(page int) string { return fmt.Sprint(viewAccount, refOf(a.Name), ":", page) })
	var several []telegram.Button
	if len(items) > 0 {
		several = []telegram.Button{nav(iconDelete+"Borrar varios", fmt.Sprint(viewPick, refOf(a.Name)))}
	}
	line := tallyOf(items, letGo).String()
	if note := at.note(); note != "" {
		line += ", " + note
	}
	return panel{text: titled(b.label(a), line), keys: keyboard(append(rows, turns, several, menuRow())...)}
}

// accountPanelAt opens the page with a listing, or the first one if it is no longer there.
func (b *botState) accountPanelAt(a *account.Account, items []wallapop.Item, id string) panel {
	at := slices.IndexFunc(inOrder(items, b.letGo(a)), func(item wallapop.Item) bool { return item.ID == id })
	return b.accountPanel(a, items, max(0, at)/perPage)
}

// marks go before a listing, and are in the order they are shown.
const (
	markExpired  = "⏰ "
	markUnseen   = "💤 "
	markReserved = iconReserve
)

var marks = []string{markExpired, markUnseen, markReserved, ""}

func markOf(item wallapop.Item, letGo bool) string {
	switch {
	case item.Inactive(), letGo && item.NeedsReactivation():
		return markUnseen
	case item.NeedsReactivation():
		return markExpired
	case item.IsReserved():
		return markReserved
	}
	return ""
}

func inOrder(items []wallapop.Item, letGo map[string]bool) []wallapop.Item {
	rank := func(item wallapop.Item) int { return slices.Index(marks, markOf(item, letGo[item.ID])) }
	return slices.SortedStableFunc(slices.Values(items), func(a, b wallapop.Item) int { return cmp.Compare(rank(a), rank(b)) })
}

func itemLabel(item wallapop.Item, letGo bool) string {
	return markOf(item, letGo) + item.Title + ", " + euros(item.Price)
}

// itemPanel leaves out what Wallapop refuses. Without knowing it, it offers everything.
func itemPanel(a *account.Account, item wallapop.Item, letGo bool, actions wallapop.Actions) panel {
	button := func(label, view, style string) telegram.Button {
		return styled(label, fmt.Sprint(view, refOf(a.Name), ":", item.ID), style)
	}
	turn := viewLetGo
	if letGo {
		turn = viewRevive
	}
	renewed := button(ticked(!letGo, "Se renueva"), turn, "")
	state := ""
	var change []telegram.Button
	switch {
	case item.Inactive():
		state = ", inactivo por el límite de anuncios"
		change = []telegram.Button{button(iconActivate+"Activar", viewActivate, blue)}
	case item.NeedsReactivation() && letGo:
		state = ", caducado, no se renueva"
		change = []telegram.Button{button(iconRenew+"Renovar", viewRevive, "")}
	case item.NeedsReactivation():
		state = ", caducado"
		change = []telegram.Button{button(iconRenew+"Renovar", viewRevive, blue)}
	case item.IsReserved():
		state = ", reservado"
		change = []telegram.Button{button(iconUnreserve+"Quitar reserva", viewUnreserve, ""), renewed}
	case actions.Refused(wallapop.ActionReserve):
		change = []telegram.Button{renewed}
	default:
		change = []telegram.Button{button(iconReserve+"Reservar", viewReserve, ""), renewed}
	}
	text := markOf(item, letGo) + bold(item.Title) + "\n" + telegram.Escape(euros(item.Price)) + state
	last := []telegram.Button{backTo(pageView(a, item.ID)), openWallapop(itemURL(item.Slug))}
	if actions.Locked() {
		return panel{text: text + "\nWallapop no deja cambiarlo ahora", keys: keyboard(last)}
	}
	if !actions.Refused(wallapop.ActionDelete) {
		last = append(last, button(iconDelete+"Borrar", viewDeleteOne, ""))
	}
	return panel{text: text, keys: keyboard(append(inPairs(change), last)...)}
}

// notReloaded tells what was done to a listing although the list could not be read after it.
func (b *botState) notReloaded(a *account.Account, item wallapop.Item, done string, err error) panel {
	b.forgetItems(a)
	p := b.errorPanel(a, err, reloadView(a))
	p.text = bold(item.Title) + "\n" + done + "\n⚠️ No he podido releer la lista: " + reason(err)
	return p
}

func (b *botState) errorPanel(a *account.Account, err error, again string) panel {
	return panel{text: "⚠️ " + named(b.label(a), reason(err)), keys: retryKeys(again)}
}

func retryKeys(again string) *telegram.Keyboard {
	return keyboard(append(menuRow(), styled(iconRetry+"Reintentar", again, blue)))
}
