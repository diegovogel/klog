package seed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io/fs"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// The developer's accounts. The administrator is DatabaseSeeder's, whose
// password anyone can read in the repository, so `klog seed` asks first.
const (
	AdminEmail    = "diego@birdboar.co"
	adminName     = "Diego Vogel"
	adminPassword = "pass"

	// UserFactory's accounts, which MemorySeeder adds until there are two
	// users.
	memberName     = "Sample Member"
	memberPassword = "password"
)

var memberEmails = []string{"member@example.com", "second.member@example.com"}

// seededMemories is MemorySeeder's count, one a day back from now.
const seededMemories = 400

// devSeeder is DatabaseSeeder and the four seeders it calls, each a method.
// The choices come from a fixed seed, so two runs on empty databases write
// the same text.
type devSeeder struct {
	db  *store.DB
	d   Deps
	src *rand.ChaCha8 // the file names' random bytes
	r   *rand.Rand    // the choices
}

func newDevSeeder(db *store.DB, d Deps) *devSeeder {
	seed := [32]byte{'k', 'l', 'o', 'g', ' ', 's', 'e', 'e', 'd'}
	return &devSeeder{db: db, d: d, src: rand.NewChaCha8(seed), r: rand.New(rand.NewChaCha8(seed))}
}

// Dev is `php artisan db:seed`. It adds to whatever the database holds, in
// short transactions, so it can run beside the server. A second run fails on
// the administrator, its first write.
func Dev(ctx context.Context, db *store.DB, d Deps) error {
	s := newDevSeeder(db, d)
	for _, step := range []func(context.Context) error{s.admin, s.memories, s.clippings, s.media, s.tags} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *devSeeder) admin(ctx context.Context) error {
	return s.user(ctx, adminName, AdminEmail, adminPassword, store.RoleAdmin, false)
}

// user adds an account; a factory one is verified and remembered, as
// UserFactory makes it.
func (s *devSeeder) user(ctx context.Context, name, email, password string, role store.UserRole, factory bool) error {
	hash, err := s.d.Hash(ctx, password)
	if err != nil {
		return fmt.Errorf("seed: hashing a password: %w", err)
	}
	token, err := secret.Alphanumeric(s.d.Rand, 10)
	if err != nil {
		return err
	}
	now := s.d.Now()
	return s.db.Write(ctx, func(tx *store.Tx) error {
		id, err := store.InsertUser(ctx, tx, store.NewUserRow{Name: name, Email: email, Password: hash, Role: role}, now)
		if err != nil || !factory {
			return err
		}
		if err := store.AcceptInviteUser(ctx, tx, id, name, hash, now); err != nil {
			return err
		}
		_, err = store.SetRememberTokenIfEmpty(ctx, tx, id, token)
		return err
	})
}

// memories is MemorySeeder.
func (s *devSeeder) memories(ctx context.Context) error {
	users, err := store.UsersByName(ctx, s.db.Read())
	if err != nil {
		return err
	}
	if missing := 2 - len(users); missing > 0 {
		for _, email := range memberEmails[:missing] {
			if err := s.user(ctx, memberName, email, memberPassword, store.RoleMember, true); err != nil {
				return err
			}
		}
		if users, err = store.UsersByName(ctx, s.db.Read()); err != nil {
			return err
		}
	}
	now := s.d.Now().UTC()
	for i := range seededMemories {
		date := now.AddDate(0, 0, -i)
		m := store.NewMemory{
			UserID:     pick(s.r, users).ID,
			Title:      store.NewText(title(s.r)),
			Content:    store.NewText(paragraph(s.r, between(s.r, 0, 4))),
			MemoryDate: store.NewText(store.FormatTime(date)),
		}
		if err := s.db.Write(ctx, func(tx *store.Tx) error {
			_, err := store.CreateMemory(ctx, tx, m, date)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// all is Memory::all(): every live memory, those from before the seed too.
func (s *devSeeder) all(ctx context.Context) ([]store.Memory, error) {
	return store.MemoriesForDelete(ctx, s.db.Read(), nil)
}

// clippings is WebClippingSeeder: a fifth of the memories get one to three.
// The addresses are on example.com, which resolves nowhere interesting.
func (s *devSeeder) clippings(ctx context.Context) error {
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if between(s.r, 1, 10) > 2 {
			continue
		}
		urls := make([]string, between(s.r, 1, 3))
		for i := range urls {
			urls[i] = "https://example.com/" + strings.Join(someWords(s.r, 3), "-")
		}
		if err := s.db.Write(ctx, func(tx *store.Tx) error {
			return store.AddClippings(ctx, tx, m.ID, urls, s.d.Now())
		}); err != nil {
			return err
		}
	}
	return nil
}

// The placeholder pictures MediaSeeder draws. The video and audio names
// stand for files nothing writes, as in PHP.
var (
	sampleImages = []string{"sample-image-portrait.jpg", "sample-image-landscape.jpg"}
	sampleVideos = []string{"sample-video-portrait.MOV", "sample-video-landscape.MOV"}
	sampleAudio  = []string{"sample-audio.m4a"}
)

// sample is MediaFactory's choice of type and file name for a MIME type.
func (s *devSeeder) sample(t store.MediaType) string {
	switch t {
	case store.MediaImage:
		return pick(s.r, sampleImages)
	case store.MediaVideo:
		return pick(s.r, sampleVideos)
	}
	return pick(s.r, sampleAudio)
}

// media is MediaSeeder: most memories get pictures, videos, audio or a mix,
// every memory without content gets some, and every clipping a screenshot.
func (s *devSeeder) media(ctx context.Context) error {
	if err := s.drawSamples(); err != nil {
		return err
	}
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.Content.Valid && between(s.r, 1, 10) > 8 {
			continue
		}
		var mimes []string
		switch between(s.r, 1, 4) {
		case 1:
			mimes = repeat("image/jpeg", between(s.r, 1, 10))
		case 2:
			mimes = repeat("video/quicktime", between(s.r, 1, 3))
		case 3:
			mimes = repeat("audio/mp4", between(s.r, 1, 2))
		default:
			mimes = make([]string, between(s.r, 1, 5))
			for i := range mimes {
				mimes[i] = pick(s.r, media.Types()).Value
			}
		}
		if err := s.addMedia(ctx, store.MediableMemory, m.ID, mimes); err != nil {
			return err
		}
	}
	clips, err := store.LiveClippingIDs(ctx, s.db.Read())
	if err != nil {
		return err
	}
	for _, id := range clips {
		if err := s.addMedia(ctx, store.MediableWebClipping, id, []string{"image/jpeg"}); err != nil {
			return err
		}
	}
	return nil
}

func repeat(v string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// addMedia writes one row for each MIME type, all on one owner.
func (s *devSeeder) addMedia(ctx context.Context, owner store.MediableType, id int64, mimes []string) error {
	now := s.d.Now()
	return s.db.Write(ctx, func(tx *store.Tx) error {
		for _, mime := range mimes {
			kind, ok := media.Lookup(mime)
			if !ok {
				return fmt.Errorf("seed: unknown MIME type %q", mime)
			}
			name := s.sample(kind.MediaType)
			uuid, err := secret.UUID4(s.src)
			if err != nil {
				return err
			}
			captured := now.Add(-time.Duration(s.r.Int64N(int64(5 * 365 * 24 * time.Hour))))
			if _, err := store.AddMedia(ctx, tx, store.NewMedia{
				MediableType: owner, MediableID: id,
				Filename: uuid, OriginalFilename: name, Path: name,
				MimeType: mime, Type: kind.MediaType, Size: int64(between(s.r, 1_000_000, 9_999_999)),
				Status: store.ProcessingComplete, CapturedAt: store.NewText(store.FormatTime(captured)),
			}, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// drawSamples writes the two placeholder JPEGs where they are missing.
func (s *devSeeder) drawSamples() error {
	for _, sample := range []struct {
		name          string
		width, height int
	}{{"sample-image-landscape.jpg", 800, 600}, {"sample-image-portrait.jpg", 600, 800}} {
		name := "media/" + sample.name
		if _, err := s.d.Data.Lstat(name); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("seed: %w", err)
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, placeholder(sample.width, sample.height), &jpeg.Options{Quality: 85}); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		if err := s.d.Data.MkdirAll("media", 0o700); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
		if err := s.d.Data.WriteFile(name, b.Bytes(), 0o600); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	return nil
}

// placeholder is MediaSeeder's picture: three blocks on a sand background.
func placeholder(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	// imagefilledrectangle includes both corners.
	fill := func(x1, y1, x2, y2 int, r, g, b uint8) {
		draw.Draw(img, image.Rect(x1, y1, x2+1, y2+1), image.NewUniform(color.RGBA{r, g, b, 255}), image.Point{}, draw.Src)
	}
	const pad = 50
	midX, midY := width/2+pad/2, height/2
	fill(0, 0, width-1, height-1, 220, 200, 180)
	fill(pad, pad, midX-10, midY-10, 180, 90, 53)
	fill(midX+10, pad, width-pad, midY-10, 200, 160, 130)
	fill(pad, midY+10, width-pad, height-pad, 160, 180, 160)
	return img
}

// tags is TagSeeder: one new tag for every ten memories, and up to five of
// all the tags on each memory.
func (s *devSeeder) tags(ctx context.Context) error {
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	now := s.d.Now()
	if err := s.db.Write(ctx, func(tx *store.Tx) error {
		for n := (len(all) + 9) / 10; n > 0; {
			name := strings.Join(someWords(s.r, between(s.r, 1, 2)), " ")
			slug := memories.Slug(name)
			_, taken, err := store.TagBySlugWithTrashed(ctx, tx, slug)
			if err != nil {
				return err
			}
			if taken {
				continue
			}
			if _, err := store.CreateTag(ctx, tx, name, slug, now); err != nil {
				return err
			}
			n--
		}
		return nil
	}); err != nil {
		return err
	}
	tags, err := store.TagsByName(ctx, s.db.Read())
	if err != nil {
		return err
	}
	for _, m := range all {
		var names []string
		for _, i := range s.r.Perm(len(tags))[:min(between(s.r, 0, 5), len(tags))] {
			names = append(names, tags[i].Name)
		}
		if err := s.db.Write(ctx, func(tx *store.Tx) error {
			return memories.AttachTagNames(ctx, tx, m.ID, names, s.d.Now())
		}); err != nil {
			return err
		}
	}
	return nil
}
