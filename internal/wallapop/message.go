package wallapop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// The web chat publishes straight to PubNub, with these public client keys and a token per user.
const (
	DefaultPubNubURL = "https://ps1.pndsn.com"
	PathChatToken    = "/api/v3/instant-messaging/token"

	pubnubPublishKey   = "pub-c-255dc549-86f5-4abd-8b9e-921d5a02fde7"
	pubnubSubscribeKey = "sub-c-89405e27-d4df-4d87-aca1-d6e9118f0a0d"
	pubnubSDK          = "PubNub-JS-Web/13.0.3"

	chatAppVersion = "8.3485.0"
	chatOSWeb      = "0"
)

var (
	// ErrOutcomeUnknown means that what was asked may or may not have been done: asking again could repeat it.
	ErrOutcomeUnknown = errors.New("wallapop: no confirmation, it may have been done")
	// ErrOtherUser means the session no longer belongs to the user the conversation is from.
	ErrOtherUser = errors.New("wallapop: the conversation belongs to another user than the session")
)

type chatBody struct {
	ID      string      `json:"id"`
	Payload chatPayload `json:"payload"`
}

type chatPayload struct {
	Text string `json:"text"`
}

type chatMeta struct {
	Type           string     `json:"type"`
	Sender         chatSender `json:"sender"`
	ToUserHash     string     `json:"to_user_hash"`
	FromUserHash   string     `json:"from_user_hash"`
	ConversationID string     `json:"conversation_hash"`
}

type chatSender struct {
	Platform chatPlatform `json:"platform"`
}

type chatPlatform struct {
	AppVersion string `json:"app_version"`
	OSVersion  string `json:"os_version"`
}

// SendMessage succeeds only once the server has confirmed the message.
func (c *Client) SendMessage(ctx context.Context, conv Conversation, text string) error {
	switch {
	case strings.TrimSpace(text) == "":
		return errors.New("wallapop: an empty message cannot be sent")
	case conv.ID == "", conv.Channel == "", conv.WithID == "":
		return errors.New("wallapop: the conversation has no id, channel or recipient, so it cannot be answered")
	}

	if err := c.checkUser(ctx, conv); err != nil {
		return err
	}
	var chat struct {
		Token string `json:"token"`
	}
	if _, err := c.do(ctx, http.MethodGet, PathChatToken, nil, nil, &chat); err != nil {
		return err
	}
	if chat.Token == "" {
		return fmt.Errorf("wallapop: %s answered no token", PathChatToken)
	}

	target, err := c.publishURL(conv, text, conv.SelfID, chat.Token)
	if err != nil {
		return err
	}
	return c.publish(ctx, target)
}

// checkUser answers ErrOtherUser when the session is not of the user whose conversation it is.
func (c *Client) checkUser(ctx context.Context, conv Conversation) error {
	me, err := c.me(ctx)
	switch {
	case err != nil:
		return err
	case me.ID == "":
		return fmt.Errorf("wallapop: %s answered no user id", PathMe)
	case me.ID != conv.SelfID:
		return ErrOtherUser
	}
	return nil
}

func (c *Client) publishURL(conv Conversation, text, selfID, token string) (string, error) {
	message, err := compactJSON(chatBody{ID: randomUUID(), Payload: chatPayload{Text: text}})
	if err != nil {
		return "", err
	}
	meta, err := compactJSON(chatMeta{
		Type:           "text",
		Sender:         chatSender{Platform: chatPlatform{AppVersion: chatAppVersion, OSVersion: chatOSWeb}},
		ToUserHash:     conv.WithID,
		FromUserHash:   selfID,
		ConversationID: conv.ID,
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/publish/%s/%s/0/%s/0/%s?meta=%s&uuid=%s&pnsdk=%s&auth=%s",
		c.PubNubURL, pubnubPublishKey, pubnubSubscribeKey, escape(conv.Channel), escape(message),
		escape(meta), escape(selfID), escape(pubnubSDK), escape(token)), nil
}

func (c *Client) publish(ctx context.Context, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return errors.New("wallapop: the message does not make a valid request")
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Origin", DefaultWebURL)
	req.Header.Set("Referer", DefaultWebURL+"/")

	resp, err := c.Publisher.Do(req)
	if err != nil {
		return publishFailure(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	switch {
	// The web app takes a 403 as sent, without saying why, so it proves nothing.
	case resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w: the chat answered 403", ErrOutcomeUnknown)
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return fmt.Errorf("wallapop: the chat refused the message (%d)", resp.StatusCode)
	case err != nil:
		return publishFailure(err)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: the chat answered %d", ErrOutcomeUnknown, resp.StatusCode)
	}
	return confirmed(raw)
}

// publishFailure drops the *url.Error wrapper, whose message is the full URL: the token and the text.
func publishFailure(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if neverLeft(err) {
		return fmt.Errorf("wallapop: the message was not sent: %w", err)
	}
	return fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
}

// neverLeft means there was not even a connection.
func neverLeft(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// confirmed reads [1,"Sent","<timetoken>"], or [0,"<reason>","<timetoken>"] for a refusal.
func confirmed(raw []byte) error {
	var answer []any
	if json.Unmarshal(raw, &answer) != nil || len(answer) != 3 {
		return fmt.Errorf("%w: unreadable answer", ErrOutcomeUnknown)
	}
	timetoken, _ := answer[2].(string)
	switch {
	case answer[0] == 0.0:
		return fmt.Errorf("wallapop: the chat refused the message: %v", answer[1])
	case answer[0] == 1.0 && answer[1] == "Sent" && timetoken != "":
		return nil
	}
	return fmt.Errorf("%w: unexpected answer", ErrOutcomeUnknown)
}

// compactJSON leaves <, > and & as they are, like the browser: the text travels in the URL, which has
// a length limit.
func compactJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func randomUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// escape is encodeURIComponent: PubNub reads a + in a path as a plus, not as a space.
func escape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
