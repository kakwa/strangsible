package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"
)

// Every list endpoint answers with the same envelope: records plus links for walking the list.
// Cursors are opaque; they encode an item's key and the direction of travel.
const (
	defaultListLimit = 50
	maxListLimit     = 200
)

type cursorKey interface {
	~uint64 | ~string
}

type listCursor[K cursorKey] struct {
	ID  *K     `json:"id"`
	Dir string `json:"dir,omitempty"`
}

// listLinks is the `_links` object of every list response; next/prev and *_qs stay
// empty for pages that do not exist, so the JSON shape never changes per page.
type listLinks struct {
	Limit   int               `json:"limit"`
	HasMore bool              `json:"has_more"`
	Self    string            `json:"self"`
	First   string            `json:"first"`
	Next    string            `json:"next"`
	Prev    string            `json:"prev"`
	NextQS  map[string]string `json:"next_qs"`
	PrevQS  map[string]string `json:"prev_qs"`
}

// listPage is the JSON envelope shared by all listing endpoints.
type listPage[T any] struct {
	Data  []T       `json:"data"`
	Links listLinks `json:"_links"`
}

// matchFilter reports whether any value matches the case-insensitive `match` substring filter
// (absent/blank matches all); applied before pagination so cursors stay stable.
func matchFilter(r *http.Request, values ...string) bool {
	needle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("match")))
	if needle == "" {
		return true
	}
	return slices.ContainsFunc(values, func(v string) bool {
		return strings.Contains(strings.ToLower(v), needle)
	})
}

func pageLimit(r *http.Request, def int) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, probInvalidLimitOrCursor.new("limit must be a positive integer")
	}
	return min(n, maxListLimit), nil
}

var cursorDecoders = []*base64.Encoding{
	base64.RawURLEncoding, base64.RawStdEncoding,
	base64.URLEncoding, base64.StdEncoding,
}

func decodeCursor[K cursorKey](s string) (*listCursor[K], error) {
	if s == "" {
		return nil, nil
	}
	var raw []byte
	var err error
	for _, enc := range cursorDecoders {
		if raw, err = enc.DecodeString(s); err == nil {
			break
		}
	}
	if err != nil {
		return nil, probInvalidLimitOrCursor.new("invalid cursor")
	}
	var c listCursor[K]
	if err := json.Unmarshal(raw, &c); err != nil || c.ID == nil {
		return nil, probInvalidLimitOrCursor.new("invalid cursor")
	}
	if c.Dir != "" && c.Dir != "prev" && c.Dir != "next" {
		return nil, probInvalidLimitOrCursor.new("invalid cursor direction")
	}
	return &c, nil
}

func encodeCursor[K cursorKey](key K, dir string) string {
	raw, _ := json.Marshal(listCursor[K]{ID: &key, Dir: dir})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// paginate slices an already-sorted, filtered list by limit and cursor, building links
// for surrounding pages; it validates the query first so bad input gets a 400.
func paginate[T any, K cursorKey](r *http.Request, items []T, defLimit int, key func(T) K) (listPage[T], error) {
	limit, err := pageLimit(r, defLimit)
	if err != nil {
		return listPage[T]{}, err
	}
	cur, err := decodeCursor[K](r.URL.Query().Get("cursor"))
	if err != nil {
		return listPage[T]{}, err
	}

	start, end := 0, 0
	if cur == nil || cur.Dir == "" || cur.Dir == "next" {
		if cur != nil {
			if i := slices.IndexFunc(items, func(item T) bool { return key(item) == *cur.ID }); i >= 0 {
				start = i + 1
			}
		}
		end = min(start+limit, len(items))
	} else { // dir == "prev": the page ending just before the cursor's item
		end = len(items)
		if i := slices.IndexFunc(items, func(item T) bool { return key(item) == *cur.ID }); i >= 0 {
			end = i
		}
		start = max(0, end-limit)
	}

	data := make([]T, end-start)
	copy(data, items[start:end])

	q := r.URL.Query()
	q.Set("limit", strconv.Itoa(limit))
	firstQS := cursorQS(q, "")
	nextQS, prevQS := map[string]string{}, map[string]string{}
	var next, prev string
	if end < len(items) {
		nextQS = cursorQS(q, encodeCursor(key(items[end-1]), ""))
		next = requestURL(r, nextQS)
	}
	if start > 0 {
		prevQS = cursorQS(q, encodeCursor(key(items[start]), "prev"))
		prev = requestURL(r, prevQS)
	}

	return listPage[T]{
		Data: data,
		Links: listLinks{
			Limit:   limit,
			HasMore: end < len(items),
			Self:    requestURLRaw(r, r.URL.RawQuery),
			First:   requestURL(r, firstQS),
			Next:    next,
			Prev:    prev,
			NextQS:  nextQS,
			PrevQS:  prevQS,
		},
	}, nil
}

// writePage paginates items and writes the 200 JSON list response.
func writePage[T any, K cursorKey](c *echo.Context, items []T, defLimit int, key func(T) K) error {
	page, err := paginate(c.Request(), items, defLimit, key)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

// cursorQS builds the query-string map advertised in next_qs/prev_qs.
func cursorQS(q url.Values, cursor string) map[string]string {
	out := make(map[string]string, len(q)+1)
	for k, values := range q {
		if k == "cursor" {
			continue
		}
		if len(values) > 0 {
			out[k] = values[0]
		}
	}
	if cursor != "" {
		out["cursor"] = cursor
	}
	return out
}

func requestURL(r *http.Request, q map[string]string) string {
	values := url.Values{}
	for k, v := range q {
		values.Set(k, v)
	}
	return requestURLRaw(r, values.Encode())
}

func requestURLRaw(r *http.Request, rawQuery string) string {
	scheme := "http"
	switch {
	case r.URL.Scheme != "":
		scheme = r.URL.Scheme
	case r.TLS != nil:
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = strings.TrimSpace(strings.Split(proto, ",")[0])
	}
	host := r.Host
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
		host = strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	u := url.URL{Scheme: scheme, Host: host, Path: r.URL.Path, RawQuery: rawQuery}
	return u.String()
}
