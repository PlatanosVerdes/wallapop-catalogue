package wallapop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	PathInbox = "/bff/messaging/inbox"

	// The server's own maximum.
	inboxPageSize = 30

	offerLinkPart = "/chat/offer/"
)

type Conversation struct {
	ID   string
	With string
	// WithID is who a message goes to.
	WithID   string
	BuyerID  string
	ItemID   string
	Item     string
	ItemSlug string
	Price    Price
	Mine     bool
	Unread   int
	Channel  string
	Messages []ChatMessage // newest first
}

type ChatMessage struct {
	ID       string
	Mine     bool
	Kind     string // "text", "delivery_generic"...
	Text     string
	At       time.Time
	OfferURL string
}

type inboxPage struct {
	NextFrom      string              `json:"next_from"`
	Conversations []inboxConversation `json:"conversations"`
}

type inboxConversation struct {
	Hash string `json:"hash"`
	Sale struct {
		Buyer struct {
			Hash string `json:"hash"`
		} `json:"buyer"`
	} `json:"sale"`
	WithUser struct {
		Hash string `json:"hash"`
		Name string `json:"name"`
	} `json:"with_user"`
	Item struct {
		Hash   string `json:"hash"`
		Title  string `json:"title"`
		Slug   string `json:"slug"`
		IsMine bool   `json:"is_mine"`
		Price  Price  `json:"price"`
	} `json:"item"`
	Messages struct {
		Messages []inboxMessage `json:"messages"`
	} `json:"messages"`
	Unread  int    `json:"unread_messages"`
	Channel string `json:"channel"`
}

type inboxMessage struct {
	ID        string          `json:"id"`
	FromSelf  bool            `json:"from_self"`
	Text      string          `json:"text"`
	Timestamp int64           `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// Inbox answers the newest conversations first; next is empty on the last page.
func (c *Client) Inbox(ctx context.Context, from string, messages int) (list []Conversation, next string, err error) {
	query := url.Values{}
	query.Set("page_size", strconv.Itoa(inboxPageSize))
	query.Set("max_messages", strconv.Itoa(messages))
	if from != "" {
		query.Set("from", from)
	}

	var page inboxPage
	if _, err := c.do(ctx, http.MethodGet, PathInbox, query, nil, &page); err != nil {
		return nil, "", err
	}
	for _, conv := range page.Conversations {
		if conv.Hash == "" {
			continue
		}
		list = append(list, conv.conversation())
	}
	return list, page.NextFrom, nil
}

func (raw inboxConversation) conversation() Conversation {
	conv := Conversation{
		ID:       raw.Hash,
		With:     raw.WithUser.Name,
		WithID:   raw.WithUser.Hash,
		BuyerID:  raw.Sale.Buyer.Hash,
		ItemID:   raw.Item.Hash,
		Item:     raw.Item.Title,
		ItemSlug: raw.Item.Slug,
		Price:    raw.Item.Price,
		Mine:     raw.Item.IsMine,
		Unread:   raw.Unread,
		Channel:  raw.Channel,
	}
	for _, m := range raw.Messages.Messages {
		conv.Messages = append(conv.Messages, ChatMessage{
			ID:       m.ID,
			Mine:     m.FromSelf,
			Kind:     m.Type,
			Text:     m.Text,
			At:       timeFromMillis(m.Timestamp),
			OfferURL: offerLink(m.Payload),
		})
	}
	return conv
}

// offerLink reads the payload, a JSON document inside a string. One it cannot read has no link.
func offerLink(payload json.RawMessage) string {
	var inner string
	if json.Unmarshal(payload, &inner) != nil {
		return ""
	}
	var content struct {
		Buttons []struct {
			Action string `json:"action"`
		} `json:"buttons"`
	}
	if json.Unmarshal([]byte(inner), &content) != nil {
		return ""
	}
	for _, button := range content.Buttons {
		if strings.Contains(button.Action, offerLinkPart) {
			return button.Action
		}
	}
	return ""
}
