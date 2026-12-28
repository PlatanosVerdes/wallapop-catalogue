// Package telegram talks to the Bot API: messages out, updates in.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const api = "https://api.telegram.org/bot"

type Bot struct {
	Token string
	Chat  string
	HTTP  *http.Client
	// Poll has its own client: a long poll would trip the send timeout.
	Poll   *http.Client
	APIURL string
}

func New(token, chat string) *Bot {
	return &Bot{
		Token:  token,
		Chat:   chat,
		HTTP:   &http.Client{Timeout: 20 * time.Second},
		Poll:   &http.Client{Timeout: 2 * pollSeconds * time.Second},
		APIURL: api,
	}
}

// pollSeconds is how long Telegram holds an empty getUpdates open.
const pollSeconds = 30

func (b *Bot) Enabled() bool { return b != nil && b.Token != "" && b.Chat != "" }

func (b *Bot) To(chat string) *Bot {
	other := *b
	other.Chat = chat
	return &other
}

func (b *Bot) Text(ctx context.Context, text string, keys *Keyboard) error {
	_, err := b.Send(ctx, text, keys)
	return err
}

// Send answers the id of the message, so it can be edited or deleted later.
func (b *Bot) Send(ctx context.Context, text string, keys *Keyboard) (int64, error) {
	form := url.Values{}
	if err := withKeys(form, keys); err != nil {
		return 0, err
	}
	return b.send(ctx, text, form)
}

// Reply hangs the text from another message, or sends it loose when that one is gone.
func (b *Bot) Reply(ctx context.Context, to int64, text string, keys *Keyboard) (int64, error) {
	form := url.Values{"reply_parameters": {fmt.Sprintf(`{"message_id":%d,"allow_sending_without_reply":true}`, to)}}
	if err := withKeys(form, keys); err != nil {
		return 0, err
	}
	return b.send(ctx, text, form)
}

// Ask opens the phone's keyboard already replying to the message.
func (b *Bot) Ask(ctx context.Context, text string) (int64, error) {
	return b.send(ctx, text, url.Values{"reply_markup": {`{"force_reply":true}`}})
}

func (b *Bot) send(ctx context.Context, text string, form url.Values) (int64, error) {
	if !b.Enabled() {
		return 0, nil
	}
	form.Set("chat_id", b.Chat)
	form.Set("text", text)
	form.Set("parse_mode", "HTML")
	form.Set("disable_web_page_preview", "true")
	var sent struct {
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if err := b.do(ctx, "sendMessage", form, &sent); err != nil {
		return 0, err
	}
	return sent.Result.MessageID, nil
}

// ErrRefused is a message Telegram will never take as it is, so sending it again is no use.
var ErrRefused = errors.New("telegram: refused")

// ErrGone is a message that can no longer be edited or deleted: removed, or too old.
var ErrGone = errors.New("telegram: the message is gone")

// EditText rewrites a message in place; the same text and buttons again is not an error.
func (b *Bot) EditText(ctx context.Context, messageID int64, text string, keys *Keyboard) error {
	if !b.Enabled() || messageID == 0 {
		return nil
	}
	form := url.Values{
		"chat_id":                  {b.Chat},
		"message_id":               {strconv.FormatInt(messageID, 10)},
		"text":                     {text},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}
	if keys == nil {
		keys = &Keyboard{}
	}
	if err := withKeys(form, keys); err != nil {
		return err
	}
	if form.Get("reply_markup") == "" {
		form.Set("reply_markup", `{"inline_keyboard":[]}`)
	}
	err := b.call(ctx, "editMessageText", form)
	switch {
	case err == nil, strings.Contains(err.Error(), "message is not modified"):
		return nil
	case strings.Contains(err.Error(), "message to edit not found"), strings.Contains(err.Error(), "can't be edited"):
		return fmt.Errorf("%w: %v", ErrGone, err)
	}
	return err
}

// Delete works on the bot's messages and, in a private chat, on the person's, for 48 hours.
func (b *Bot) Delete(ctx context.Context, messageID int64) error {
	if !b.Enabled() || messageID == 0 {
		return nil
	}
	return b.call(ctx, "deleteMessage", url.Values{
		"chat_id":    {b.Chat},
		"message_id": {strconv.FormatInt(messageID, 10)},
	})
}

func (b *Bot) call(ctx context.Context, method string, form url.Values) error {
	return b.do(ctx, method, form, nil)
}

func (b *Bot) do(ctx context.Context, method string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		b.APIURL+b.Token+"/"+method, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := b.HTTP.Do(req)
	if err != nil {
		return transportError(method, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 400 {
		// The token is in the URL, so the error never includes it.
		err := fmt.Errorf("telegram %s answered %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
		if resp.StatusCode == http.StatusBadRequest {
			return fmt.Errorf("%w: %w", ErrRefused, err)
		}
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// transportError drops the *url.Error wrapper, whose message is the full URL and so the token.
func transportError(method string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("telegram %s: %w", method, err)
}

// Escape protects what HTML parse mode reads as markup; listing titles are full of it.
func Escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// A token has one reader: Telegram answers a second getUpdates caller with 409.

type Chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

func (c Chat) Name() string {
	name := c.Title
	if name == "" {
		name = strings.TrimSpace(c.FirstName + " " + c.LastName)
	}
	if c.Username != "" {
		if name == "" {
			return "@" + c.Username
		}
		name += " (@" + c.Username + ")"
	}
	if name == "" {
		return strconv.FormatInt(c.ID, 10)
	}
	return name
}

type Message struct {
	MessageID int64     `json:"message_id"`
	Date      int64     `json:"date"`
	Text      string    `json:"text"`
	Chat      Chat      `json:"chat"`
	Location  *Location `json:"location"`
	ReplyTo   *Message  `json:"reply_to_message"`
}

type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	Data    string   `json:"data"`
	Message *Message `json:"message"`
}

// Updates with offset 0 answers everything not confirmed yet; an offset confirms what is below it.
func (b *Bot) Updates(ctx context.Context, offset int64) ([]Update, error) {
	if !b.Enabled() {
		return nil, nil
	}

	form := url.Values{
		"timeout": {strconv.Itoa(pollSeconds)},
		// An update type left out of this list is never delivered.
		"allowed_updates": {`["message","callback_query"]`},
	}
	if offset != 0 {
		form.Set("offset", strconv.FormatInt(offset, 10))
	}

	var answer struct {
		OK     bool     `json:"ok"`
		Result []Update `json:"result"`
	}
	if err := b.get(ctx, "getUpdates", form, &answer); err != nil {
		return nil, err
	}
	return answer.Result, nil
}

type Command struct {
	Name        string `json:"command"`
	Description string `json:"description"`
}

func (b *Bot) SetCommands(ctx context.Context, commands []Command) error {
	if !b.Enabled() {
		return nil
	}
	encoded, err := json.Marshal(commands)
	if err != nil {
		return err
	}
	return b.call(ctx, "setMyCommands", url.Values{"commands": {string(encoded)}})
}

func (b *Bot) get(ctx context.Context, method string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		b.APIURL+b.Token+"/"+method+"?"+form.Encode(), nil)
	if err != nil {
		return err
	}

	resp, err := b.Poll.Do(req)
	if err != nil {
		return transportError(method, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("telegram %s answered %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, out)
}

type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
	URL  string `json:"url,omitempty"`
	// Style is "danger", "success" or "primary".
	Style string `json:"style,omitempty"`
}

type Keyboard struct {
	Rows [][]Button `json:"inline_keyboard"`
}

// DataLimit is Telegram's cap on callback_data; going over refuses the whole message.
const DataLimit = 64

var ErrDataTooLong = errors.New("telegram: callback data is over 64 bytes")

func withKeys(form url.Values, keys *Keyboard) error {
	if keys == nil || len(keys.Rows) == 0 {
		return nil
	}
	for _, row := range keys.Rows {
		for _, button := range row {
			if len(button.Data) > DataLimit {
				return fmt.Errorf("%w: %q", ErrDataTooLong, button.Data)
			}
		}
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	form.Set("reply_markup", string(encoded))
	return nil
}

// Answer must be sent whatever the outcome: the phone spins until it arrives.
func (b *Bot) Answer(ctx context.Context, queryID, notice string) error {
	if !b.Enabled() {
		return nil
	}
	form := url.Values{"callback_query_id": {queryID}}
	if notice != "" {
		form.Set("text", Cut(notice, noticeLimit))
	}
	return b.call(ctx, "answerCallbackQuery", form)
}

func (b *Bot) EditKeys(ctx context.Context, messageID int64, keys *Keyboard) error {
	if !b.Enabled() || messageID == 0 {
		return nil
	}
	form := url.Values{
		"chat_id":    {b.Chat},
		"message_id": {strconv.FormatInt(messageID, 10)},
	}
	if keys == nil {
		keys = &Keyboard{}
	}
	if err := withKeys(form, keys); err != nil {
		return err
	}
	// An empty keyboard must be sent as an object, or the old buttons stay.
	if form.Get("reply_markup") == "" {
		form.Set("reply_markup", `{"inline_keyboard":[]}`)
	}
	return b.call(ctx, "editMessageReplyMarkup", form)
}

const noticeLimit = 200

// TextLimit is Telegram's cap on a message, counted like Size once the markup is parsed.
const TextLimit = 4096

// Size is a text's length as Telegram counts it: in UTF-16 units.
func Size(s string) int { return len(utf16.Encode([]rune(s))) }

// Cut shortens plain text: markup would be left open.
func Cut(s string, limit int) string {
	if Size(s) <= limit {
		return s
	}
	size := 1
	for i, r := range s {
		if size += utf16.RuneLen(r); size > limit {
			return s[:i] + "…"
		}
	}
	return s
}
