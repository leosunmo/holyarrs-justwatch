package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const justwatchUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"

const searchJustWatchQuery = `query GetSearchResults($country: Country!, $language: Language!, $first: Int!, $search: String!) {
  popularTitles(country: $country, first: $first, filter: {searchQuery: $search}) {
    edges {
      node {
        objectId
        objectType
        content(country: $country, language: $language) {
          title
          originalReleaseYear
          fullPath
        }
        offers(country: $country, platform: WEB) {
          monetizationType
          retailPrice(language: $language)
          package {
            clearName
          }
        }
      }
    }
  }
}`

type jwRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

type jwResponse struct {
	Data struct {
		PopularTitles struct {
			Edges []struct {
				Node jwNode `json:"node"`
			} `json:"edges"`
		} `json:"popularTitles"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type jwNode struct {
	ObjectID   int64     `json:"objectId"`
	ObjectType string    `json:"objectType"`
	Content    jwContent `json:"content"`
	Offers     []jwOffer `json:"offers"`
}

type jwContent struct {
	Title               string `json:"title"`
	OriginalReleaseYear *int   `json:"originalReleaseYear"`
	FullPath            string `json:"fullPath"`
}

type jwOffer struct {
	MonetizationType string     `json:"monetizationType"`
	RetailPrice      *string    `json:"retailPrice"`
	Package          *jwPackage `json:"package"`
}

type jwPackage struct {
	ClearName string `json:"clearName"`
}

func (a *app) lookupJustWatch(ctx context.Context, t hTitle) (cacheEntry, error) {
	vars := map[string]any{
		"country":  a.cfg.country,
		"language": "en",
		"first":    8,
		"search":   strings.TrimSpace(t.Name),
	}
	nodes, err := a.searchJustWatch(ctx, vars)
	if err != nil {
		return cacheEntry{}, err
	}
	n := pickNode(nodes, t)
	if n == nil {
		return cacheEntry{Found: false}, nil
	}
	return cacheEntry{
		Found:  true,
		URL:    justwatchPageURL(n.Content.FullPath),
		Offers: aggregateOffers(n.Offers),
	}, nil
}

func (a *app) searchJustWatch(ctx context.Context, vars map[string]any) ([]jwNode, error) {
	body, err := json.Marshal(jwRequest{Query: searchJustWatchQuery, Variables: vars})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.jwEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("User-Agent", justwatchUserAgent)
	resp, err := a.jw.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("justwatch answered %d", resp.StatusCode)
	}
	var out jwResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("justwatch answer: %w", err)
	}
	if len(out.Errors) > 0 {
		msg := out.Errors[0].Message
		if msg == "" {
			msg = "unknown error"
		}
		return nil, fmt.Errorf("justwatch: %s", msg)
	}
	nodes := make([]jwNode, 0, len(out.Data.PopularTitles.Edges))
	for _, e := range out.Data.PopularTitles.Edges {
		nodes = append(nodes, e.Node)
	}
	return nodes, nil
}

func pickNode(nodes []jwNode, t hTitle) *jwNode {
	want := "MOVIE"
	if t.Kind == "show" {
		want = "SHOW"
	}
	names := nameSet(t)
	var sameKind []*jwNode
	for i := range nodes {
		n := &nodes[i]
		if n.ObjectType != want {
			continue
		}
		if strings.TrimSpace(n.Content.Title) == "" && strings.TrimSpace(n.Content.FullPath) == "" {
			continue
		}
		sameKind = append(sameKind, n)
	}
	if len(sameKind) == 0 {
		return nil
	}
	year := 0
	if t.Year != nil {
		year = *t.Year
	}
	for _, n := range sameKind {
		if year != 0 && nodeYear(n) == year && names[normalizeName(n.Content.Title)] {
			return n
		}
	}
	for _, n := range sameKind {
		if year != 0 && nodeYear(n) == year {
			return n
		}
	}
	var byName *jwNode
	for _, n := range sameKind {
		if !names[normalizeName(n.Content.Title)] {
			continue
		}
		if byName == nil {
			byName = n
			continue
		}
		if year != 0 && absInt(nodeYear(n)-year) < absInt(nodeYear(byName)-year) {
			byName = n
		}
	}
	if byName != nil {
		return byName
	}
	if year == 0 {
		return sameKind[0]
	}
	return nil
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func nodeYear(n *jwNode) int {
	if n.Content.OriginalReleaseYear == nil {
		return 0
	}
	return *n.Content.OriginalReleaseYear
}

func nameSet(t hTitle) map[string]bool {
	m := map[string]bool{}
	add := func(s string) {
		if n := normalizeName(s); n != "" {
			m[n] = true
		}
	}
	add(t.Name)
	for _, n := range t.OtherNames {
		add(n)
	}
	return m
}

func normalizeName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		} else {
			space = true
		}
	}
	return b.String()
}

func justwatchPageURL(fullPath string) string {
	p := strings.TrimSpace(fullPath)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if strings.ContainsAny(p, " \t\r\n") {
		return ""
	}
	return "https://www.justwatch.com" + p
}

func aggregateOffers(offers []jwOffer) []cachedOffer {
	type key struct{ provider, kind, label string }
	best := map[key]*cachedOffer{}
	for _, o := range offers {
		if o.Package == nil {
			continue
		}
		provider := cleanText(o.Package.ClearName, 200)
		if provider == "" {
			continue
		}
		kind, label, ok := classifyOffer(o.MonetizationType)
		if !ok {
			continue
		}
		price := ""
		if o.RetailPrice != nil {
			price = cleanText(*o.RetailPrice, 80)
		}
		k := key{provider, kind, label}
		cur, exists := best[k]
		if !exists {
			best[k] = &cachedOffer{Provider: provider, Kind: kind, Label: label, Price: price}
			continue
		}
		if price != "" && (cur.Price == "" || priceLess(price, cur.Price)) {
			cur.Price = price
		}
	}
	out := make([]cachedOffer, 0, len(best))
	for _, o := range best {
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := offerRank(out[i]), offerRank(out[j])
		if ri != rj {
			return ri < rj
		}
		li, lj := labelRank(out[i].Label), labelRank(out[j].Label)
		if li != lj {
			return li < lj
		}
		pi, pj := strings.ToLower(out[i].Provider), strings.ToLower(out[j].Provider)
		if pi != pj {
			return pi < pj
		}
		return out[i].Provider < out[j].Provider
	})
	return out
}

func classifyOffer(t string) (kind, label string, ok bool) {
	switch t {
	case "FLATRATE":
		return "stream", "Stream", true
	case "FREE":
		return "stream", "Free", true
	case "ADS":
		return "stream", "With ads", true
	case "RENT":
		return "rent", "Rent", true
	case "BUY":
		return "buy", "Buy", true
	default:
		return "", "", false
	}
}

func offerRank(o cachedOffer) int {
	switch o.Kind {
	case "stream":
		return 0
	case "rent":
		return 1
	case "buy":
		return 2
	default:
		return 3
	}
}

func labelRank(label string) int {
	switch label {
	case "Stream", "Rent", "Buy":
		return 0
	case "Free":
		return 1
	case "With ads":
		return 2
	default:
		return 3
	}
}

var priceNumber = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

func priceValue(s string) (float64, bool) {
	m := priceNumber.FindString(s)
	if m == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.Replace(m, ",", ".", 1), 64)
	return v, err == nil
}

func priceLess(a, b string) bool {
	av, aok := priceValue(a)
	bv, bok := priceValue(b)
	if aok && bok {
		return av < bv
	}
	return a < b
}

func cacheKey(country string, t hTitle) string {
	id := ""
	if v := strings.TrimSpace(t.IDs["tmdb"]); v != "" {
		id = "tmdb:" + v
	} else if v := strings.TrimSpace(t.IDs["imdb"]); v != "" {
		id = "imdb:" + v
	} else {
		id = "name:" + normalizeName(t.Name)
	}
	year := 0
	if t.Year != nil {
		year = *t.Year
	}
	return country + "|" + t.Kind + "|" + id + "|" + strconv.Itoa(year)
}
