package inbox

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Card answers the message where a conversation goes on: what took the place of this one, or the one
// a prompt belongs to.
func (b *Book) Card(message int64) (Link, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.card(message)
}

func (p *pages) card(message int64) (Link, bool) {
	for range linksKept {
		link, ok := p.find(message)
		switch {
		case !ok:
			return Link{}, false
		case link.Moved != 0:
			message = link.Moved
		case link.Card != 0:
			message = link.Card
		default:
			return link, true
		}
	}
	return Link{}, false
}

// Replace ties a link that takes the place of an older message, and what hung from it.
func (b *Book) Replace(old int64, link Link) error {
	link.Chat.Messages = nil
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if old != 0 && old != link.Message {
			for i := range p.Links {
				l := &p.Links[i]
				if l.Message == old {
					*l = Link{Message: old, Account: l.Account, Chat: l.Chat, Moved: link.Message}
				}
				if l.Moved == old {
					l.Moved = link.Message
				}
				if l.Card == old {
					l.Card = link.Message
				}
			}
			for i := range p.Replies {
				if r := &p.Replies[i]; r.Card == old {
					r.Card = link.Message
				}
			}
		}
		p.tie(link)
	})
}

// Gone forgets the oldest deleted cards of the conversation of one that was just deleted.
func (b *Book) Gone(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		at := slices.IndexFunc(p.Links, func(l Link) bool { return l.Message == message })
		if at < 0 {
			return
		}
		p.Links[at].Gone = true
		account, chat := p.Links[at].Account, p.Links[at].Chat.ID
		var gone []int64
		for _, l := range p.Links {
			if l.Gone && l.Account == account && l.Chat.ID == chat {
				gone = append(gone, l.Message)
			}
		}
		slices.Sort(gone)
		gone = gone[:max(0, len(gone)-goneKept)]
		p.Links = slices.DeleteFunc(p.Links, func(l Link) bool { return slices.Contains(gone, l.Message) })
	})
}

// Conversations answers a message of each of the latest ones of the wanted accounts, newest first.
func (b *Book) Conversations(most int, wanted func(account string) bool) []Link {
	b.mu.Lock()
	links := slices.Clone(b.Links)
	b.mu.Unlock()
	slices.SortFunc(links, func(a, b Link) int { return cmp.Compare(b.Message, a.Message) })
	var out []Link
	for _, l := range links {
		if l.Chat.ID == "" || !wanted(l.Account) || slices.ContainsFunc(out, func(o Link) bool { return o.Account == l.Account && o.Chat.ID == l.Chat.ID }) {
			continue
		}
		if out = append(out, l); len(out) == most {
			break
		}
	}
	return out
}

// Talks answers the cards of a conversation itself, oldest first. There is more than one only while an
// older one has answers that do not fit in the next.
func (b *Book) Talks(account, chat string) []Link {
	cards := slices.DeleteFunc(b.Cards(), func(l Link) bool { return !l.Live || l.Account != account || l.Chat.ID != chat })
	slices.SortFunc(cards, func(a, b Link) int { return cmp.Compare(a.Message, b.Message) })
	return cards
}

// Cards answers the messages that can be written again.
func (b *Book) Cards() []Link {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.Links), func(l Link) bool { return !l.Live && l.Text == "" && l.Notice == "" && l.Deal.Offer.ID == "" })
}

// Forget drops what is remembered of removed accounts, and answers their messages that may still have
// buttons. The replies stay as ids, so that none is taken twice.
func (b *Book) Forget(removed func(account string) bool) ([]int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var open []int64
	for _, l := range b.Links {
		if (l.Chat.ID != "" || l.Deal.Offer.ID != "") && l.Moved == 0 && !l.Closed && removed(l.Account) {
			open = append(open, l.Message)
		}
	}
	for account, message := range b.Alerts {
		if removed(account) {
			open = append(open, message)
		}
	}
	kept := func(r Reply) bool { return removed(r.Account) && (!r.Past || r.Text != "") }
	if len(open) == 0 && !slices.ContainsFunc(b.Replies, kept) && !slices.ContainsFunc(b.pages.Damaged, removed) {
		return nil, nil
	}
	return open, b.note(func(p *pages) {
		for i, r := range p.Replies {
			if removed(r.Account) {
				p.Replies[i] = Reply{Message: r.Message, Account: r.Account, State: Failed, Told: true, Past: true}
			}
		}
		p.Damaged = slices.DeleteFunc(p.Damaged, removed)
	})
}

// Close keeps of some messages only that they were of an account that is gone.
func (b *Book) Close(messages []int64) error {
	if len(messages) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		for i, l := range p.Links {
			if slices.Contains(messages, l.Message) || (l.Moved != 0 && slices.Contains(messages, l.Moved)) {
				p.Links[i] = Link{Message: l.Message, Account: l.Account, Closed: true}
			}
		}
		maps.DeleteFunc(p.Alerts, func(_ string, alert int64) bool { return slices.Contains(messages, alert) })
	})
}

// Offer answers the card of a price offer.
func (b *Book) Offer(account, offer string) (Link, bool) {
	cards := b.Cards()
	at := slices.IndexFunc(cards, func(l Link) bool { return l.Account == account && l.Deal.Offer.ID == offer })
	if at < 0 {
		return Link{}, false
	}
	return cards[at], true
}

// StartAnswer spends the question of an offer that is about to be answered.
func (b *Book) StartAnswer(message int64, question string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	link, ok := b.card(message)
	if !ok || link.Deal.Offer.ID == "" || (link.Deal.State != DealOpen && link.Deal.State != DealDraft) || question == "" || link.Deal.Question != question {
		return ErrNotThere
	}
	link.Deal.State, link.Deal.Question, link.Deal.Outcome = DealAnswering, "", ""
	return b.change(func(p *pages) { p.tie(link) })
}

// Answers are the replies a card shows with their state, oldest first.
func (b *Book) Answers(card int64) []Reply {
	return b.replies(func(r Reply) bool { return r.Card != 0 && r.Card == card && !r.Past })
}

// Written answers every reply of a conversation, whatever became of it.
func (b *Book) Written(account, chat string) []Reply {
	return b.replies(func(r Reply) bool { return r.Account == account && r.Chat.ID == chat })
}

// Mark changes where a reply is shown.
func (b *Book) Mark(message int64, change func(*Reply)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if at := p.reply(message); at >= 0 {
			change(&p.Replies[at])
		}
	})
}

func (b *Book) OpenPrompt() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Prompt
}

func (b *Book) SetPrompt(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) { p.Prompt = message })
}

func (b *Book) Alert(account string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Alerts[account]
}

// SetAlert forgets the one of the account when the message is 0.
func (b *Book) SetAlert(account string, message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		if message == 0 {
			delete(p.Alerts, account)
			return
		}
		if p.Alerts == nil {
			p.Alerts = map[string]int64{}
		}
		p.Alerts[account] = message
	})
}

func (b *Book) Damaged(account string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.pages.Damaged, account)
}

func (b *Book) SetDamaged(account string, damaged bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		p.Damaged = slices.DeleteFunc(p.Damaged, func(other string) bool { return other == account })
		if damaged {
			p.Damaged = append(p.Damaged, account)
		}
	})
}

func (b *Book) Throw(messages ...int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		for _, m := range messages {
			p.Litter = append(p.Litter, Litter{Message: m, Since: time.Now()})
		}
	})
}

// TakeLitter answers the messages to delete by now and forgets them.
func (b *Book) TakeLitter(before time.Time) ([]int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []int64
	for _, l := range b.Litter {
		if !l.Since.After(before) {
			out = append(out, l.Message)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, b.note(func(p *pages) {
		p.Litter = slices.DeleteFunc(p.Litter, func(l Litter) bool { return slices.Contains(out, l.Message) })
	})
}

// StartWipe remembers a message with a session until EndWipe, across restarts.
func (b *Book) StartWipe(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) { p.Wipes = append(p.Wipes, message) })
}

func (b *Book) EndWipe(message int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		p.Wipes = slices.DeleteFunc(p.Wipes, func(m int64) bool { return m == message })
	})
}

func (b *Book) Wiping() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.Wipes)
}
