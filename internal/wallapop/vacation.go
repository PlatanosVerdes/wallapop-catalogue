package wallapop

import (
	"context"
	"net/http"
	"time"
)

const (
	PathVacationView = "/bff/user/preferences/vacation_mode/view"
	PathVacation     = "/api/v3/user/preferences/vacation_mode"

	// VacationDays is how far ahead the site lets it end.
	VacationDays = 45

	deadlineLayout = "02/01/2006"
)

type Vacation struct {
	On bool
	// Until is its last whole day, zero when the site does not say.
	Until time.Time
	// Conditions are the site's own words about what it does.
	Conditions []string
}

func (c *Client) Vacation(ctx context.Context) (Vacation, error) {
	var view struct {
		Enabled    bool   `json:"enabled"`
		Deadline   string `json:"deadline"`
		Conditions []struct {
			Text string `json:"text"`
		} `json:"conditions"`
	}
	if _, err := c.do(ctx, http.MethodGet, PathVacationView, nil, nil, &view); err != nil {
		return Vacation{}, err
	}
	vacation := Vacation{On: view.Enabled}
	if until, err := time.ParseInLocation(deadlineLayout, view.Deadline, time.Local); err == nil && view.Enabled {
		vacation.Until = until
	}
	for _, condition := range view.Conditions {
		vacation.Conditions = append(vacation.Conditions, condition.Text)
	}
	return vacation, nil
}

// SetVacation turns it on until the end of that day, or off with a zero date.
func (c *Client) SetVacation(ctx context.Context, until time.Time) error {
	body := struct {
		Enabled  bool   `json:"enabled"`
		Deadline string `json:"deadline"`
	}{Enabled: !until.IsZero()}
	if body.Enabled {
		body.Deadline = until.Format(deadlineLayout)
	}
	_, err := c.do(ctx, http.MethodPut, PathVacation, nil, body, nil)
	return err
}
