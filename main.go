package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	pollPath          = "/api/v1/plugin-hooks/sections"
	titlePath         = "/api/v1/titles/"
	sectionBudget     = 1500 * time.Millisecond
	cacheTTL          = 12 * time.Hour
	maxCardRows       = 20
	pollTimeout       = 40 * time.Second
	justwatchEndpoint = "https://apis.justwatch.com/graphql"
	defaultCountry    = "US"
)

type config struct {
	target     string
	token      string
	dataDir    string
	country    string
	showStream bool
	showRent   bool
	showBuy    bool
}

func (c config) includes(kind string) bool {
	switch kind {
	case "stream":
		return c.showStream
	case "rent":
		return c.showRent
	case "buy":
		return c.showBuy
	default:
		return false
	}
}

type hookJob struct {
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Payload json.RawMessage `json:"payload"`
}

type card struct {
	Title string `json:"title"`
	Rows  []row  `json:"rows"`
}

type row struct {
	Text string `json:"text"`
	Sub  string `json:"sub,omitempty"`
	Link string `json:"link,omitempty"`
}

type hTitle struct {
	ID         int64             `json:"id"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	Year       *int              `json:"year"`
	OtherNames []string          `json:"other_names"`
	IDs        map[string]string `json:"ids"`
}

type app struct {
	cfg        config
	hc         *http.Client
	jw         *http.Client
	cache      *offerCache
	jwEndpoint string
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg := readConfig()
	cache := loadCache(cachePath(cfg.dataDir))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if cfg.target == "" || cfg.token == "" {
		log.Printf("missing HOLYARRS_PLUGIN_TARGET or HOLYARRS_PLUGIN_TOKEN; waiting for shutdown")
		<-ctx.Done()
		log.Printf("stopped")
		return
	}

	a := newApp(cfg, cache)
	if err := a.run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("stopped: %v", err)
	}
	if err := a.cache.save(); err != nil {
		log.Printf("save cache: %v", err)
	}
	log.Printf("stopped")
}

func readConfig() config {
	country := strings.ToUpper(strings.TrimSpace(os.Getenv("HOLYARRS_PLUGIN_SETTING_COUNTRY")))
	if !validCountry(country) {
		country = defaultCountry
	}
	dataDir := os.Getenv("HOLYARRS_PLUGIN_DATA")
	if dataDir == "" {
		dataDir = os.Getenv("HOME")
	}
	return config{
		target:     strings.TrimRight(strings.TrimSpace(os.Getenv("HOLYARRS_PLUGIN_TARGET")), "/"),
		token:      strings.TrimSpace(os.Getenv("HOLYARRS_PLUGIN_TOKEN")),
		dataDir:    dataDir,
		country:    country,
		showStream: envBool("HOLYARRS_PLUGIN_SETTING_SHOW_STREAM", true),
		showRent:   envBool("HOLYARRS_PLUGIN_SETTING_SHOW_RENT", true),
		showBuy:    envBool("HOLYARRS_PLUGIN_SETTING_SHOW_BUY", true),
	}
}

func envBool(name string, def bool) bool {
	s, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(s) == "" {
		return def
	}
	b, err := strconv.ParseBool(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return b
}

func validCountry(s string) bool {
	if len(s) != 2 {
		return false
	}
	for i := range 2 {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func cachePath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "cache.json")
}

func newApp(cfg config, cache *offerCache) *app {
	hc := &http.Client{Timeout: pollTimeout}
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := t.Clone()
		tr.Proxy = nil // talk straight to HolyArrs; only JustWatch uses the sandbox proxy
		hc.Transport = tr
	}
	return &app{
		cfg:        cfg,
		hc:         hc,
		jw:         &http.Client{Timeout: 10 * time.Second},
		cache:      cache,
		jwEndpoint: justwatchEndpoint,
	}
}

func (a *app) run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		job, got, err := a.poll(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("poll: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			continue
		}
		backoff = time.Second
		if !got {
			continue
		}
		a.handleJob(ctx, job)
	}
}

func (a *app) poll(ctx context.Context) (*hookJob, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.target+pollPath, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.token)
	req.Header.Set("Accept", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, false, nil
	case http.StatusOK:
		var j hookJob
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&j); err != nil {
			return nil, false, fmt.Errorf("job: %w", err)
		}
		if j.ID == "" {
			return nil, false, errors.New("job has no id")
		}
		return &j, true, nil
	default:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, false, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
}

func (a *app) handleJob(ctx context.Context, j *hookJob) {
	c, err := a.sectionCard(ctx, j)
	if err != nil {
		log.Printf("section %s: %v", j.ID, err)
	}
	var data any
	if c != nil {
		data = c
	}
	if err := a.answer(ctx, j.ID, data); err != nil {
		log.Printf("answer %s: %v", j.ID, err)
	}
}

func (a *app) answer(ctx context.Context, jobID string, data any) error {
	body, err := json.Marshal(struct {
		Job  string `json:"job"`
		Data any    `json:"data"`
	}{Job: jobID, Data: data})
	if err != nil {
		return err
	}
	ansCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ansCtx, http.MethodPost, a.cfg.target+pollPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func (a *app) sectionCard(ctx context.Context, j *hookJob) (*card, error) {
	if j.Op != "section" {
		return nil, nil
	}
	var payload struct {
		TitleID int64 `json:"title_id"`
	}
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		return nil, fmt.Errorf("payload: %w", err)
	}
	if payload.TitleID <= 0 {
		return nil, nil
	}

	workCtx, cancel := context.WithTimeout(ctx, sectionBudget)
	defer cancel()

	t, err := a.fetchTitle(workCtx, payload.TitleID)
	if err != nil {
		return nil, fmt.Errorf("title %d: %w", payload.TitleID, err)
	}
	if t.Kind != "movie" && t.Kind != "show" {
		return nil, nil
	}
	if strings.TrimSpace(t.Name) == "" {
		return nil, nil
	}

	key := cacheKey(a.cfg.country, t)
	if entry, ok := a.cache.get(key); ok && time.Since(entry.FetchedAt) < cacheTTL {
		return buildCard(a.cfg, entry), nil
	}

	result, err := a.lookupJustWatch(workCtx, t)
	if err == nil {
		result.FetchedAt = time.Now()
		a.cache.set(key, result)
		if err := a.cache.save(); err != nil {
			log.Printf("save cache: %v", err)
		}
		return buildCard(a.cfg, result), nil
	}
	if entry, ok := a.cache.get(key); ok {
		log.Printf("justwatch %q: %v; using cached result", t.Name, err)
		return buildCard(a.cfg, entry), nil
	}
	return nil, fmt.Errorf("justwatch %q: %w", t.Name, err)
}

func (a *app) fetchTitle(ctx context.Context, id int64) (hTitle, error) {
	var t hTitle
	url := fmt.Sprintf("%s%s%d", a.cfg.target, titlePath, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return t, err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.token)
	req.Header.Set("Accept", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return t, fmt.Errorf("title route answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&t); err != nil {
		return t, fmt.Errorf("title answer: %w", err)
	}
	return t, nil
}

func buildCard(cfg config, entry cacheEntry) *card {
	if !entry.Found {
		return nil
	}
	link := cleanLink(entry.URL)
	matched := providerRows(cfg, entry.Offers, link)
	if len(matched) == 0 {
		text := "Not available in " + cfg.country
		sub := "JustWatch has no offers here"
		if len(entry.Offers) > 0 {
			text = "No matching offers"
			sub = "Change the offer settings to see more"
		}
		r := row{Text: cleanText(text, 200), Sub: cleanText(sub, 200)}
		if link != "" {
			r.Link = link
		}
		return &card{Title: "Where to watch", Rows: []row{r}}
	}
	if len(matched) > maxCardRows {
		matched = matched[:maxCardRows-1]
		more := row{Text: "More on JustWatch"}
		if link != "" {
			more.Link = link
		}
		matched = append(matched, more)
	}
	return &card{Title: "Where to watch", Rows: matched}
}

// providerRows groups offers by provider so each service appears once, with
// its offer types and prices on the line under it: "Rent SEK 39 · Buy SEK 59".
func providerRows(cfg config, offers []cachedOffer, link string) []row {
	byProvider := map[string][]cachedOffer{}
	for _, o := range offers {
		if !cfg.includes(o.Kind) {
			continue
		}
		provider := cleanText(o.Provider, 200)
		if provider == "" {
			continue
		}
		byProvider[provider] = append(byProvider[provider], o)
	}
	type group struct {
		provider string
		offers   []cachedOffer
		rank     int
	}
	groups := make([]group, 0, len(byProvider))
	for provider, list := range byProvider {
		sort.SliceStable(list, func(i, j int) bool {
			ri, rj := offerRank(list[i]), offerRank(list[j])
			if ri != rj {
				return ri < rj
			}
			return labelRank(list[i].Label) < labelRank(list[j].Label)
		})
		groups = append(groups, group{provider: provider, offers: list, rank: offerRank(list[0])})
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].rank != groups[j].rank {
			return groups[i].rank < groups[j].rank
		}
		a, b := strings.ToLower(groups[i].provider), strings.ToLower(groups[j].provider)
		if a != b {
			return a < b
		}
		return groups[i].provider < groups[j].provider
	})
	rows := make([]row, 0, len(groups))
	for _, g := range groups {
		seen := map[string]bool{}
		parts := make([]string, 0, len(g.offers))
		for _, o := range g.offers {
			label := o.Label
			if label == "" {
				label = o.Kind
			}
			if o.Price != "" {
				label += " " + o.Price
			}
			if seen[label] {
				continue
			}
			seen[label] = true
			parts = append(parts, label)
		}
		r := row{Text: g.provider, Sub: cleanText(strings.Join(parts, " · "), 200)}
		if link != "" {
			r.Link = link
		}
		rows = append(rows, r)
	}
	return rows
}

func cleanLink(link string) string {
	link = strings.TrimSpace(link)
	if strings.HasPrefix(link, "https://www.justwatch.com/") {
		return link
	}
	return ""
}

func cleanText(s string, max int) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("<", "", ">", "").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}
