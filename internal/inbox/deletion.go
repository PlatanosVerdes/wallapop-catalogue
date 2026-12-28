package inbox

import (
	"slices"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// Deletion is a confirmed list of listings to delete. It is kept until its outcome is told, so a stop
// halfway can be explained.
type Deletion struct {
	ID string `json:"id"`
	// Account is its name in the settings.
	Account string `json:"account"`
	// Message is the panel it was confirmed in.
	Message int64 `json:"message"`
	// Cut means the service stopped before the end. It is never resumed.
	Cut   bool      `json:"cut,omitempty"`
	Items []Deleted `json:"items"`
}

type Deleted struct {
	ID    string         `json:"id"`
	Title string         `json:"title"`
	Price wallapop.Price `json:"price"`
	State DeletedState   `json:"state,omitempty"`
	// Why says what went wrong.
	Why string `json:"why,omitempty"`
}

type DeletedState string

const (
	// Waiting is a listing nobody has tried to delete.
	Waiting DeletedState = ""
	// Trying is saved before the call, and stays when the call fails: it may have worked all the same.
	Trying DeletedState = "trying"
	Gone   DeletedState = "gone"
	Kept   DeletedState = "kept"
)

func (b *Book) AddDeletion(d Deletion) error {
	d.Items = slices.Clone(d.Items)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.change(func(p *pages) { p.Deletions = append(p.Deletions, d) })
}

func (b *Book) Deletion(id string) (Deletion, bool) {
	for _, d := range b.PendingDeletions() {
		if d.ID == id {
			return d, true
		}
	}
	return Deletion{}, false
}

func (b *Book) PendingDeletions() []Deletion {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := slices.Clone(b.Deletions)
	for i := range list {
		list[i].Items = slices.Clone(list[i].Items)
	}
	return list
}

// SaveDeletion replaces a deletion with how it goes now.
func (b *Book) SaveDeletion(d Deletion) error {
	d.Items = slices.Clone(d.Items)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		for i := range p.Deletions {
			if p.Deletions[i].ID == d.ID {
				p.Deletions[i] = d
			}
		}
	})
}

func (b *Book) DropDeletion(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.note(func(p *pages) {
		p.Deletions = slices.DeleteFunc(p.Deletions, func(d Deletion) bool { return d.ID == id })
	})
}
