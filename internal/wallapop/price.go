package wallapop

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var priceText = regexp.MustCompile(`(?i)^(\d{1,3}(?:\.\d{3})+|\d+)(?:[.,](\d{1,2}))?[\s\x{a0}\x{202f}]*(?:€|EUR|euros?)?$`)

// ParsePrice reads euros as they are written in Spanish, like "1.200,50 €" or just "95".
func ParsePrice(text string) (Price, error) {
	m := priceText.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return Price{}, fmt.Errorf("wallapop: %q is not a price", text)
	}
	amount, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ".", "")+"."+m[2]+"0", 64)
	if err != nil {
		return Price{}, fmt.Errorf("wallapop: %q is not a price: %w", text, err)
	}
	return Price{Amount: amount, Currency: "EUR"}, nil
}

func (p Price) Cents() int64 { return int64(math.Round(p.Amount * 100)) }
