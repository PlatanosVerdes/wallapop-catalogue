package wallapop

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestVacation(t *testing.T) {
	t.Parallel()
	day := time.Date(2027, 1, 15, 0, 0, 0, 0, time.Local)
	for name, tc := range map[string]struct {
		answer string
		want   Vacation
	}{
		"off":          {`{"enabled":false,"conditions":[{"icon":"check","text":"One"},{"icon":"check","text":"Two"}]}`, Vacation{Conditions: []string{"One", "Two"}}},
		"on":           {`{"enabled":true,"deadline":"15/01/2027"}`, Vacation{On: true, Until: day}},
		"an old date":  {`{"enabled":false,"deadline":"15/01/2027"}`, Vacation{}},
		"an odd date":  {`{"enabled":true,"deadline":"soon"}`, Vacation{On: true}},
		"without date": {`{"enabled":true}`, Vacation{On: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.URL.RequestURI(); got != "GET /bff/user/preferences/vacation_mode/view" {
					t.Errorf("called %s", got)
				}
				io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			got, err := newTestClient(srv.URL, &fakeSession{access: "tok"}).Vacation(context.Background())
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestSetVacation(t *testing.T) {
	t.Parallel()
	for want, until := range map[string]time.Time{
		`{"enabled":true,"deadline":"05/01/2027"}`: time.Date(2027, 1, 5, 0, 0, 0, 0, time.Local),
		`{"enabled":false,"deadline":""}`:          {},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if got := r.Method + " " + r.URL.Path + " " + string(body); got != "PUT /api/v3/user/preferences/vacation_mode "+want {
				t.Errorf("called %s", got)
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		if err := newTestClient(srv.URL, &fakeSession{access: "tok"}).SetVacation(context.Background(), until); err != nil {
			t.Error(err)
		}
		srv.Close()
	}
}
