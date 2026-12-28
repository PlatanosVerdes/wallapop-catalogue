package main

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

// The styles of a button. A message has one blue at most, the usual next step.
const (
	green = "success"
	red   = "danger"
	blue  = "primary"
)

// The icon of each action, the same in every screen.
const (
	iconListings    = "📦 "
	iconMessages    = "💬 "
	iconWaiting     = "🔵 "
	iconRead        = "☑️ "
	iconAccounts    = "⚙️ "
	iconHolidays    = "🏖 "
	iconEndHolidays = "🏁 "
	iconDate        = "📅 "
	iconAnswer      = "↩️ "
	iconRetry       = "🔄 "
	iconDiscard     = "🧹 "
	iconCancel      = "🚫 "
	iconOffer       = "💶 "
	iconAccept      = "✅ "
	iconReject      = "❌ "
	iconRenew       = "♻️ "
	iconActivate    = "▶️ "
	iconReserve     = "🔖 "
	iconUnreserve   = "🔓 "
	iconDelete      = "🗑 "
	iconSession     = "🔑 "
	iconSave        = "💾 "
	iconAdd         = "➕ "
	iconRemove      = "🚪 "
	iconHide        = "🙈 "
	iconShow        = "👁 "
	iconPrevious    = "⬅️ "
	iconNext        = "➡️ "
)

// The icon of how something stands.
const (
	isWaiting  = "⏳ "
	isOffer    = "💶 "
	isDone     = "✅ "
	isRejected = "❌ "
	isExpired  = "⌛ "
	isSold     = "🛒 "
	isShipping = "📦 "
	isUnknown  = "❓ "
)

const (
	// halfRow is how wide a label can be in half a row on a phone, with an emoji counted as two.
	halfRow = 14
	perPage = 10
)

type panel struct {
	text string
	keys *telegram.Keyboard
	// yes is the button that answers a question.
	yes string
}

func nav(label, view string) telegram.Button { return telegram.Button{Text: label, Data: view} }

func styled(label, view, style string) telegram.Button {
	return telegram.Button{Text: label, Data: view, Style: style}
}

// titleOf heads a screen or a card. The text is HTML.
func titleOf(icon, text string) string { return icon + "<b>" + text + "</b>" }

func ticked(on bool, label string) string {
	if on {
		return "✅ " + label
	}
	return "⬜ " + label
}

func openWallapop(url string) telegram.Button { return telegram.Button{Text: "Wallapop", URL: url} }

func keyboard(rows ...[]telegram.Button) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	for _, row := range rows {
		if len(row) > 0 {
			keys.Rows = append(keys.Rows, row)
		}
	}
	return keys
}

func viewOf(view string, parts ...any) string {
	return strings.TrimSpace(fmt.Sprintln(append([]any{view}, parts...)...))
}

func backTo(view string) telegram.Button {
	if view == viewHome {
		return nav("‹ Menú", viewHome)
	}
	return nav("‹ Volver", view)
}

func menuRow() []telegram.Button { return []telegram.Button{backTo(viewHome)} }

// question always has the way back on the left, away from the yes.
func question(text, back string, yes telegram.Button) panel {
	return panel{text: text, keys: keyboard([]telegram.Button{backTo(back), yes}), yes: yes.Data}
}

func width(label string) int {
	size := 0
	for _, r := range label {
		switch {
		case r == '\ufe0f' || r == '\u200d':
		case r >= '\u2190':
			size += 2
		default:
			size++
		}
	}
	return size
}

// inPairs puts two buttons in a row, and alone those that would be cut.
func inPairs(buttons []telegram.Button) [][]telegram.Button {
	var rows [][]telegram.Button
	half := false
	for _, b := range buttons {
		fits := width(b.Text) <= halfRow
		if half && fits {
			rows[len(rows)-1] = append(rows[len(rows)-1], b)
			half = false
			continue
		}
		rows, half = append(rows, []telegram.Button{b}), fits
	}
	return rows
}

// paged answers the part of a list in a page, which is moved into range.
type paged struct{ page, pages, from, to int }

func pageOfList(length, page, perPage int) paged {
	pages := max(1, (length+perPage-1)/perPage)
	page = max(0, min(page, pages-1))
	return paged{page: page, pages: pages, from: page * perPage, to: min(length, (page+1)*perPage)}
}

// note is empty with a single page.
func (p paged) note() string {
	if p.pages == 1 {
		return ""
	}
	return fmt.Sprintf("página %d de %d", p.page+1, p.pages)
}

func (p paged) turns(view func(page int) string) []telegram.Button {
	return p.turnsNamed("Anteriores", "Siguientes", view)
}

func (p paged) turnsNamed(before, after string, view func(page int) string) []telegram.Button {
	var row []telegram.Button
	if p.page > 0 {
		row = append(row, nav(iconPrevious+before, view(p.page-1)))
	}
	if p.page < p.pages-1 {
		row = append(row, nav(iconNext+after, view(p.page+1)))
	}
	return row
}

// titled puts what is about an account under its name, which is empty when there is only one.
func titled(name, body string) string {
	if name == "" {
		return sentence(body)
	}
	return bold(name) + "\n" + sentence(body)
}

// named writes a line about an account after its name.
func named(name, line string) string {
	if name == "" {
		return sentence(line)
	}
	return bold(name) + " " + line
}

// sentence only touches a line that begins with a word, whatever emoji it has before.
func sentence(line string) string {
	at := strings.IndexFunc(line, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '&' || r == '<'
	})
	if at < 0 {
		return line
	}
	for _, r := range line[at:] {
		return line[:at] + string(unicode.ToUpper(r)) + line[at+len(string(r)):]
	}
	return line
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// day is when in one word, for a list.
func day(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch t.Format("2006-01-02") {
	case now.Format("2006-01-02"):
		return t.Format("15:04")
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "Ayer"
	}
	if t.Year() != now.Year() {
		return t.Format("2/1/06")
	}
	return t.Format("2/1")
}

func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch t.Format("2006-01-02") {
	case now.Format("2006-01-02"):
		return "hoy " + t.Format("15:04")
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return "ayer " + t.Format("15:04")
	}
	return t.Format("2/1 15:04")
}
