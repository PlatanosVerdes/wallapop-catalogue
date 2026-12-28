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

// ClockSlack is how far Wallapop's clock may be behind.
const ClockSlack = time.Minute

const (
	PathInbox = "/bff/messaging/inbox"

	// The server's own maximum.
	inboxPageSize = 30

	offerLinkPart = "/chat/offer/"
)

type Conversation struct {
	ID string
	// SelfID is the user whose inbox this came from.
	SelfID string
	With   string
	// WithID is who a message goes to.
	WithID   string
	BuyerID  string
	ItemID   string
	Item     string
	ItemSlug string
	Price    Price
	Mine     bool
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

// Inbox is one page, the newest conversations first. Next is empty on the last one.
type Inbox struct {
	Conversations []Conversation
	Next          string
	Unreadable    []Unreadable
}

// Unreadable is a part of the inbox left out because it was not in a known shape. The ids are empty
// when not even they could be read.
type Unreadable struct {
	ConversationID string
	MessageID      string // empty when it is the whole conversation
}

// id takes what the API sends as a string or as a number.
type id string

func (i *id) UnmarshalJSON(raw []byte) error {
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		*i = id(number)
		return nil
	}
	return json.Unmarshal(raw, (*string)(i))
}

type inboxPage struct {
	UserHash      id                `json:"user_hash"`
	NextFrom      id                `json:"next_from"`
	Conversations []json.RawMessage `json:"conversations"`
}

type inboxConversation struct {
	Hash id `json:"hash"`
	Sale struct {
		Seller struct {
			Hash id `json:"hash"`
		} `json:"seller"`
		Buyer struct {
			Hash id `json:"hash"`
		} `json:"buyer"`
	} `json:"sale"`
	WithUser struct {
		Hash id     `json:"hash"`
		Name string `json:"name"`
	} `json:"with_user"`
	Item struct {
		Hash  id     `json:"hash"`
		Title string `json:"title"`
		Slug  string `json:"slug"`
		Price Price  `json:"price"`
	} `json:"item"`
	Messages struct {
		Messages []json.RawMessage `json:"messages"`
	} `json:"messages"`
	Channel string `json:"channel"`
}

type inboxMessage struct {
	ID        id              `json:"id"`
	FromSelf  bool            `json:"from_self"`
	Text      string          `json:"text"`
	Timestamp int64           `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func (c *Client) Inbox(ctx context.Context, from string, messages int) (Inbox, error) {
	query := url.Values{}
	query.Set("page_size", strconv.Itoa(inboxPageSize))
	query.Set("max_messages", strconv.Itoa(messages))
	if from != "" {
		query.Set("from", from)
	}

	var page inboxPage
	if _, err := c.do(ctx, http.MethodGet, PathInbox, query, nil, &page); err != nil {
		return Inbox{}, err
	}
	inbox := Inbox{Next: string(page.NextFrom)}
	for _, raw := range page.Conversations {
		var conv inboxConversation
		if json.Unmarshal(raw, &conv) != nil || conv.Hash == "" {
			inbox.Unreadable = append(inbox.Unreadable, Unreadable{ConversationID: idIn(raw, "hash")})
			continue
		}
		read, unreadable := conv.conversation(string(page.UserHash))
		inbox.Conversations = append(inbox.Conversations, read)
		inbox.Unreadable = append(inbox.Unreadable, unreadable...)
	}
	return inbox, nil
}

func (raw inboxConversation) conversation(self string) (conv Conversation, unreadable []Unreadable) {
	conv = Conversation{
		ID:       string(raw.Hash),
		SelfID:   self,
		With:     raw.WithUser.Name,
		WithID:   string(raw.WithUser.Hash),
		BuyerID:  string(raw.Sale.Buyer.Hash),
		ItemID:   string(raw.Item.Hash),
		Item:     raw.Item.Title,
		ItemSlug: raw.Item.Slug,
		Price:    raw.Item.Price,
		Mine:     self != "" && string(raw.Sale.Seller.Hash) == self,
		Channel:  raw.Channel,
	}
	for _, rawMessage := range raw.Messages.Messages {
		var m inboxMessage
		if json.Unmarshal(rawMessage, &m) != nil || m.Timestamp <= 0 {
			unreadable = append(unreadable, Unreadable{ConversationID: conv.ID, MessageID: idIn(rawMessage, "id")})
			continue
		}
		conv.Messages = append(conv.Messages, ChatMessage{
			ID:       string(m.ID),
			Mine:     m.FromSelf,
			Kind:     m.Type,
			Text:     m.Text,
			At:       timeFromMillis(m.Timestamp),
			OfferURL: offerLink(m.Payload),
		})
	}
	return conv, unreadable
}

// idIn finds the id of something whose other fields could not be read.
func idIn(raw json.RawMessage, field string) string {
	var fields map[string]json.RawMessage
	var found id
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields[field], &found) != nil {
		return ""
	}
	return string(found)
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
