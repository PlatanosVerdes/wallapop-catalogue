package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const laneDelete = "delete"

// running is a deletion, under way while now is true.
type running struct {
	id  string
	now bool
}

func (b *botState) isDeleting(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.deleting {
		if r.now && r.id == id {
			return true
		}
	}
	return false
}

func (b *botState) setDeleting(a *account.Account, r running) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleting[a] = r
}

// startDeletion writes the confirmed list down before touching anything, so a stop halfway can still
// be explained.
func (b *botState) startDeletion(ctx context.Context, a *account.Account, message int64, id string, chosen []wallapop.Item) error {
	d := inbox.Deletion{ID: id, Account: a.Name, Message: message}
	for _, item := range chosen {
		d.Items = append(d.Items, inbox.Deleted{ID: item.ID, Title: telegram.Cut(item.Title, titleLimit), Price: item.Price})
	}
	b.setDeleting(a, running{id: d.ID, now: true})
	if err := b.book.AddDeletion(d); err != nil {
		b.setDeleting(a, running{})
		b.log.Error("could not save what to delete", "err", err)
		return errors.New("no lo puedo guardar, no he borrado nada")
	}
	chat := b.bot.To(b.cfg.TelegramChat)
	shown := chat.EditText(ctx, message, isWaiting+"Borrando "+count(len(chosen), "anuncio", "anuncios")+"…", nil)
	b.work(laneDelete, a, func() {
		if shown == nil {
			ctx, cancel := a.Within(ctx)
			defer cancel()
			b.deleteAll(ctx, a, d, chosen)
		}
		b.finishDeletion(ctx, d.ID)
		b.setDeleting(a, running{id: d.ID})
	})
	return shown
}

// deleteAll deletes the confirmed listings one by one, leaving out any that changed since.
func (b *botState) deleteAll(ctx context.Context, a *account.Account, d inbox.Deletion, confirmed []wallapop.Item) {
	save := func() error {
		err := b.book.SaveDeletion(d)
		if err != nil {
			b.log.Error("could not save how a deletion goes", "err", err)
		}
		return err
	}
	// The rest stays untouched.
	leave := func(why string) {
		for at := range d.Items {
			if item := &d.Items[at]; item.State == inbox.Waiting {
				item.State, item.Why = inbox.Kept, why
			}
		}
		_ = save()
	}

	now, err := b.load(ctx, a)
	if err != nil {
		leave(plainReason(err, titleLimit))
		return
	}
	shop, err := b.shop(ctx, a)
	if err != nil {
		leave(plainReason(err, titleLimit))
		return
	}

	tried := false
	for at, item := range confirmed {
		entry := &d.Items[at]
		current, there := find(now, item.ID)
		switch {
		case !there:
			entry.State, entry.Why = inbox.Kept, "ya no estaba"
			continue
		case !sameListing(item, current):
			entry.State, entry.Why = inbox.Kept, "ha cambiado"
			continue
		}
		if tried {
			select {
			case <-ctx.Done():
			case <-time.After(b.pause):
			}
		}
		if ctx.Err() != nil {
			break
		}
		tried = true
		entry.State = inbox.Trying
		if save() != nil {
			entry.State = inbox.Waiting
			break
		}
		// A stop does not cut one halfway.
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
		err := shop.DeleteItem(call, item.ID)
		cancel()
		if err == nil || errors.Is(err, wallapop.ErrNotFound) {
			b.log.Info("listing deleted", "id", item.ID)
			entry.State = inbox.Gone
			_ = save()
			if err := a.LetGo.Set(item.ID, false); err != nil {
				b.log.Error("could not forget a deleted listing", "err", err)
			}
			continue
		}
		b.log.Error("could not delete a listing", "id", item.ID, "err", err)
		entry.Why = plainReason(err, titleLimit)
		if !errors.Is(err, wallapop.ErrUnauthorized) && b.itemActions(ctx, a, item.ID).Refused(wallapop.ActionDelete) {
			entry.State, entry.Why = inbox.Kept, "Wallapop no deja borrarlo"
			continue
		}
		if errors.Is(err, wallapop.ErrUnauthorized) {
			entry.State = inbox.Kept
			break
		}
	}
	leave("sin intentar")
}

// finishDeletion tells how a deletion went and forgets it once Telegram takes it. It never deletes.
func (b *botState) finishDeletion(ctx context.Context, id string) {
	d, ok := b.book.Deletion(id)
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	name, keys := "", keyboard(menuRow())
	if a, ok := b.accountNamed(d.Account); ok {
		name = b.label(a)
		keys = keyboard(append(menuRow(), nav(iconListings+"Anuncios", fmt.Sprint(viewAccount, refOf(a.Name)))))
		b.checkTried(ctx, a, &d)
		b.dropGone(a, d)
	}
	if _, err := b.place(ctx, d.Message, 0, panel{text: deletionReport(name, d), keys: keys}); err != nil {
		b.log.Error("could not tell how a deletion went, it will be tried again", "err", err)
		return
	}
	if err := b.book.DropDeletion(id); err != nil {
		b.log.Error("could not forget a deletion already told", "err", err)
	}
}

// dropGone keeps the rest of the list, or the menu would go back to the counts of the last pass.
func (b *botState) dropGone(a *account.Account, d inbox.Deletion) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := b.items[a]
	list.items = slices.DeleteFunc(slices.Clone(list.items), func(item wallapop.Item) bool {
		return slices.ContainsFunc(d.Items, func(i inbox.Deleted) bool { return i.ID == item.ID && i.State == inbox.Gone })
	})
	b.items[a] = list
}

// checkTried looks for the listings whose call did not end well: it may have worked all the same.
func (b *botState) checkTried(ctx context.Context, a *account.Account, d *inbox.Deletion) {
	if !slices.ContainsFunc(d.Items, func(i inbox.Deleted) bool { return i.State == inbox.Trying }) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	items, err := b.load(ctx, a)
	if err != nil {
		b.log.Error("could not check what was deleted", "err", err)
		return
	}
	for at := range d.Items {
		item := &d.Items[at]
		if item.State != inbox.Trying {
			continue
		}
		item.State = inbox.Gone
		if _, there := find(items, item.ID); there {
			item.State = inbox.Kept
		}
	}
	if err := b.book.SaveDeletion(*d); err != nil {
		b.log.Error("could not save how a deletion went", "err", err)
	}
}

func deletionReport(account string, d inbox.Deletion) string {
	gone, left, unknown := 0, "", ""
	for _, item := range d.Items {
		line := "\n" + listingLine(wallapop.Item{Title: item.Title, Price: item.Price})
		switch item.State {
		case inbox.Gone:
			gone++
			continue
		case inbox.Trying:
			unknown += line
			continue
		case inbox.Waiting:
			item.Why = "sin intentar"
		}
		if item.Why != "" {
			line += ": " + sentence(telegram.Escape(item.Why))
		}
		left += line
	}
	done := "nada borrado"
	if gone > 0 {
		done = count(gone, "anuncio borrado", "anuncios borrados")
	}
	text := named(account, done)
	if gone > 0 {
		text = iconDelete + text
	}
	if d.Cut {
		text += "\n⚠️ Me he reiniciado a medias, no sigo borrando"
	}
	if left != "" {
		text += "\n\n⚠️ Sin borrar:" + left
	}
	if unknown != "" {
		text += "\n\n❓ Compruébalos en Wallapop:" + unknown
	}
	return text
}
