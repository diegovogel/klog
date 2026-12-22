package seed

import (
	"context"
	"embed"
	"fmt"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// The demo's photos, a copy of database/seeders/demo-assets
// (go run ./tools/syncassets).
//
//go:embed demo-assets/*.jpg
var assets embed.FS

// Photo is one demo photo placed under media/, for its memory's row.
type Photo struct {
	file, uuid, path string
	size             int64
}

// Hashes are the demo accounts' password hashes. bcrypt is slow, so they are
// made before the transaction that uses them.
type Hashes struct{ Demo, CoParent string }

// HashDemo hashes the demo password, and a random one nobody learns for the
// co-parent.
func HashDemo(ctx context.Context, d Deps, password string) (h Hashes, err error) {
	random, err := secret.Alphanumeric(d.Rand, 32)
	if err != nil {
		return h, err
	}
	if h.Demo, err = d.Hash(ctx, password); err != nil {
		return h, fmt.Errorf("seed: hashing the demo password: %w", err)
	}
	if h.CoParent, err = d.Hash(ctx, random); err != nil {
		return h, fmt.Errorf("seed: hashing a password: %w", err)
	}
	return h, nil
}

// memoryDate is Carbon::now()->subDays($days)->setTime(19, 30).
func memoryDate(now time.Time, days int) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d-days, 19, 30, 0, 0, time.UTC)
}

// PlaceDemo writes the photos of the memories Demo is about to write, dated
// from the same now, and syncs their folders.
func PlaceDemo(d Deps, now time.Time) ([]Photo, error) {
	var photos []Photo
	var paths []string
	for _, m := range demoMemories {
		if m.photo == "" {
			continue
		}
		b, err := assets.ReadFile("demo-assets/" + m.photo)
		if err != nil {
			return nil, fmt.Errorf("seed: %w", err)
		}
		id, err := secret.UUID4(d.Rand)
		if err != nil {
			return nil, err
		}
		spooled := d.Tmp + "/" + id + ".jpg"
		if err := d.Data.WriteFile(spooled, b, 0o600); err != nil {
			return nil, fmt.Errorf("seed: writing %s: %w", m.photo, err)
		}
		path, err := media.Place(d.Data, spooled, memoryDate(now, m.days), id, "jpg")
		if err != nil {
			return nil, err
		}
		photos = append(photos, Photo{file: m.photo, uuid: id, path: path, size: int64(len(b))})
		paths = append(paths, path)
	}
	return photos, media.SyncFolders(d.Data, paths)
}

// DemoInput is what Demo writes beside the fixed family and memories.
type DemoInput struct {
	Email  string // the shared demo account's
	Hashes Hashes
	Photos []Photo // PlaceDemo's, for the same Now
	Now    time.Time
}

// CoParentEmail is the address of the demo's second account, which must never
// be the configured demo address, email.
func CoParentEmail(email string) string {
	if email == "alex@example.com" {
		return "alex.rivera@example.com"
	}
	return "alex@example.com"
}

// Demo is DemoSeeder::run on empty tables: two accounts, two children and
// the memories.
func Demo(ctx context.Context, tx *store.Tx, in DemoInput) error {
	now := in.Now
	// A missing flag means on, and the demo has no screen that turns it off.
	feature := &clippings.Feature{Now: func() time.Time { return now }}
	if err := feature.SetEnabled(ctx, tx, false); err != nil {
		return err
	}

	coParent := CoParentEmail(in.Email)
	var authors [2]int64
	for i, u := range []store.NewUserRow{
		sam:  {Name: "Sam Rivera", Email: in.Email, Password: in.Hashes.Demo, Role: store.RoleAdmin},
		alex: {Name: "Alex Rivera", Email: coParent, Password: in.Hashes.CoParent, Role: store.RoleMember},
	} {
		id, err := store.InsertUser(ctx, tx, u, now)
		if err != nil {
			return err
		}
		authors[i] = id
	}
	var kids [2]int64
	for i, name := range []string{mia: "Mia", theo: "Theo"} {
		child, err := store.CreateChild(ctx, tx, name, now)
		if err != nil {
			return err
		}
		kids[i] = child.ID
	}

	photos := map[string]Photo{}
	for _, p := range in.Photos {
		photos[p.file] = p
	}
	for _, m := range demoMemories {
		date := memoryDate(now, m.days)
		var content strings.Builder
		for _, line := range m.body {
			content.WriteString("<p>" + sanitize.Escape(line).String() + "</p>")
		}
		id, err := store.CreateMemory(ctx, tx, store.NewMemory{
			UserID:     authors[m.author],
			Title:      store.NewText(m.title),
			Content:    store.Text{V: content.String(), Valid: len(m.body) > 0},
			MemoryDate: store.NewText(store.FormatTime(date)),
		}, date)
		if err != nil {
			return err
		}
		childIDs := make([]int64, len(m.children))
		for i, c := range m.children {
			childIDs[i] = kids[c]
		}
		if err := store.AttachChildren(ctx, tx, id, childIDs, now); err != nil {
			return err
		}
		if err := memories.AttachTagNames(ctx, tx, id, m.tags, now); err != nil {
			return err
		}
		if m.photo != "" {
			p, ok := photos[m.photo]
			if !ok {
				return fmt.Errorf("seed: %s was not placed", m.photo)
			}
			if _, err := store.AddMedia(ctx, tx, store.NewMedia{
				MediableType: store.MediableMemory, MediableID: id,
				Filename: p.uuid, OriginalFilename: m.photo, MimeType: "image/jpeg", Size: p.size, Path: p.path,
				Type: store.MediaImage, Status: store.ProcessingComplete,
				CapturedAt: store.NewText(store.FormatTime(date)),
			}, now); err != nil {
				return err
			}
		}
		if c := m.clipping; c != nil {
			clip, err := store.AddClipping(ctx, tx, id, c.url, now)
			if err != nil {
				return err
			}
			if err := store.SetClippingContent(ctx, tx, clip, store.NewText(c.title), c.content, now); err != nil {
				return err
			}
		}
	}
	return nil
}
