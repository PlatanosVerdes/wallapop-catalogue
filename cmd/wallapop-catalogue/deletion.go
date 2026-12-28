package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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

func (b *botState) setDeleting(n int, r running) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleting[n] = r
}

// startDeletion writes the confirmed list down before touching anything, so a stop halfway can still
// be explained.
func (b *botState) startDeletion(ctx context.Context, n int, message int64, sel selection) error {
	d := inbox.Deletion{ID: sel.id, Account: b.accounts[n].Name, Message: message}
	for _, item := range sel.items {
		d.Items = append(d.Items, inbox.Deleted{ID: item.ID, Title: telegram.Cut(item.Title, titleLimit), Price: item.Price})
	}
	b.setDeleting(n, running{id: d.ID, now: true})
	if err := b.book.AddDeletion(d); err != nil {
		b.setDeleting(n, running{})
		b.log.Error("could not save what to delete", "err", err)
		return errors.New("no lo puedo guardar, así que no he borrado nada")
	}
	chat := b.bot.To(b.cfg.TelegramChat)
	shown := chat.EditText(ctx, message, "🗑 Borrando "+count(len(sel.items), "anuncio", "anuncios")+"…", nil)
	b.lanes.Do(laneDelete, func() {
		if shown == nil {
			b.deleteAll(ctx, n, d, sel.items)
		}
		b.finishDeletion(ctx, d.ID)
		b.setDeleting(n, running{id: d.ID})
	})
	return shown
}

// deleteAll deletes the confirmed listings one by one, leaving out any that changed since.
func (b *botState) deleteAll(ctx context.Context, n int, d inbox.Deletion, confirmed []wallapop.Item) {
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

	now, err := b.load(ctx, n)
	if err != nil {
		leave(plainReason(err, titleLimit))
		return
	}
	shop, err := b.shop(ctx, n)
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
			if err := b.accounts[n].LetGo.Set(item.ID, false); err != nil {
				b.log.Error("could not forget a deleted listing", "err", err)
			}
			continue
		}
		b.log.Error("could not delete a listing", "id", item.ID, "err", err)
		entry.Why = plainReason(err, titleLimit)
		if !errors.Is(err, wallapop.ErrUnauthorized) && b.itemActions(ctx, n, item.ID).Refused(wallapop.ActionDelete) {
			entry.State, entry.Why = inbox.Kept, "Wallapop no deja borrarlo ahora mismo"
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
	name, keys := d.Account, keyboard(menuRow())
	if n, ok := b.accountNamed(d.Account); ok {
		name = b.accountName(n)
		keys = keyboard([]telegram.Button{nav("📦 Ver anuncios", fmt.Sprint(viewAccount, n)), nav("‹ Menú", viewHome)})
		b.checkTried(ctx, n, &d)
		b.forgetItems(n)
	}
	if _, err := b.place(ctx, d.Message, 0, panel{text: deletionReport(name, d), keys: keys}); err != nil {
		b.log.Error("could not tell how a deletion went, it will be tried again", "err", err)
		return
	}
	if err := b.book.DropDeletion(id); err != nil {
		b.log.Error("could not forget a deletion already told", "err", err)
	}
}

// checkTried looks for the listings whose call did not end well: it may have worked all the same.
func (b *botState) checkTried(ctx context.Context, n int, d *inbox.Deletion) {
	if !slices.ContainsFunc(d.Items, func(i inbox.Deleted) bool { return i.State == inbox.Trying }) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	items, err := b.load(ctx, n)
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
		line := "\n- " + telegram.Escape(item.Title) + ", " + telegram.Escape(euros(item.Price))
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
			line += ": " + telegram.Escape(item.Why)
		}
		left += line
	}
	text := "🗑 " + bold(account) + "\n" + count(gone, "anuncio borrado", "anuncios borrados")
	if d.Cut {
		text += "\n\n⏳ Me he reiniciado a medias y no sigo borrando por mi cuenta."
	}
	if left != "" {
		text += "\n\n⚠️ Sin borrar:" + left
	}
	if unknown != "" {
		text += "\n\n❓ No sé si se han borrado, compruébalo en Wallapop:" + unknown
	}
	return text
}
