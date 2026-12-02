package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	revalidateTimeout = 5 * time.Second
	deleteParallelism = 8
)

type Note struct {
	Title     string
	UpdatedAt time.Time
	Markdown  string
}

type object struct {
	V         int    `json:"v"`
	Title     string `json:"title"`
	UpdatedAt string `json:"updated_at"`
	Markdown  string `json:"markdown"`
}

type Publisher struct {
	store         Storage
	publicURL     string
	revalidateURL string
	secret        string
	client        *http.Client
	wg            sync.WaitGroup
}

func New(cfg Config) *Publisher {
	if !cfg.Enabled() {
		return NewWithStorage(nil, cfg)
	}
	return NewWithStorage(NewR2(cfg), cfg)
}

func NewWithStorage(store Storage, cfg Config) *Publisher {
	p := &Publisher{
		store:     store,
		publicURL: cfg.PublicURL,
		client:    &http.Client{Timeout: revalidateTimeout},
	}
	if cfg.Revalidates() {
		p.revalidateURL = cfg.RevalidateURL
		p.secret = cfg.RevalidateSecret
	}
	return p
}

func Key(id string) string {
	return "notes/" + id + ".json"
}

func Encode(note Note) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(object{
		V:         1,
		Title:     note.Title,
		UpdatedAt: note.UpdatedAt.UTC().Format(time.RFC3339),
		Markdown:  note.Markdown,
	})
	if err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (p *Publisher) Enabled() bool {
	return p != nil && p.store != nil
}

func (p *Publisher) URL(id string) string {
	return p.publicURL + "/" + id
}

func (p *Publisher) Upload(ctx context.Context, id string, note Note) error {
	body, err := Encode(note)
	if err != nil {
		return err
	}
	if err := p.store.Put(ctx, Key(id), body); err != nil {
		return err
	}
	p.revalidate(id)
	return nil
}

func (p *Publisher) Remove(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
		sem  = make(chan struct{}, deleteParallelism)
	)
	for _, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := p.store.Delete(ctx, Key(id)); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				return
			}
			p.revalidate(id)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (p *Publisher) Wait() {
	p.wg.Wait()
}

func (p *Publisher) revalidate(id string) {
	if p.revalidateURL == "" {
		return
	}
	p.wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), revalidateTimeout)
		defer cancel()
		if err := p.send(ctx, id); err != nil {
			slog.LogAttrs(ctx, slog.LevelWarn, "folio revalidation failed",
				slog.String("publicId", id),
				slog.String("error", err.Error()),
			)
		}
	})
}

func (p *Publisher) send(ctx context.Context, id string) error {
	body, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.revalidateURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.secret)
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return errors.New("revalidate returned " + res.Status)
	}
	return nil
}
