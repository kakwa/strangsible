package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Every list endpoint answers with the same envelope: records plus links for walking the list.
// Cursors are opaque; they encode an item's key and the direction of travel.
const (
	defaultListLimit = 50
	maxListLimit     = 200
)

type listCursor struct {
	ID  json.RawMessage `json:"id"`
	Dir string          `json:"dir,omitempty"`
}

// cursorKey is the comparable form of a cursor's id. Lists keyed by a numeric
// ID compare numerically; lists without IDs use a string key.
type cursorKey struct {
	num     uint64
	text    string
	numeric bool
}

func numericKey(v uint64) cursorKey {
	return cursorKey{num: v, text: strconv.FormatUint(v, 10), numeric: true}
}

func stringKey(v string) cursorKey {
	return cursorKey{text: v}
}

func (k cursorKey) equal(other cursorKey) bool {
	return k.numeric == other.numeric && k.text == other.text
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
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), needle) {
			return true
		}
	}
	return false
}

func pageLimit(r *http.Request, def int) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, errInvalidLimitOrCursor(errInvalidLimit.Error())
	}
	if n > maxListLimit {
		return maxListLimit, nil
	}
	return n, nil
}

var errInvalidLimit = errors.New("limit must be a positive integer")

func decodeCursor(s string) (*listCursor, cursorKey, error) {
	if s == "" {
		return nil, cursorKey{}, nil
	}
	decoders := []*base64.Encoding{
		base64.RawURLEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.StdEncoding,
	}
	var raw []byte
	var err error
	for _, enc := range decoders {
		raw, err = enc.DecodeString(s)
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, cursorKey{}, errInvalidLimitOrCursor("invalid cursor")
	}
	var c listCursor
	if err := json.Unmarshal(raw, &c); err != nil || len(c.ID) == 0 {
		return nil, cursorKey{}, errInvalidLimitOrCursor("invalid cursor")
	}
	if c.Dir != "" && c.Dir != "prev" && c.Dir != "next" {
		return nil, cursorKey{}, errInvalidLimitOrCursor("invalid cursor direction")
	}
	key, err := parseCursorKey(c.ID)
	if err != nil {
		return nil, cursorKey{}, err
	}
	return &c, key, nil
}

func parseCursorKey(raw json.RawMessage) (cursorKey, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return cursorKey{}, errInvalidLimitOrCursor("invalid cursor id")
	}
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseUint(string(x), 10, 64)
		if err != nil {
			return cursorKey{}, errInvalidLimitOrCursor("invalid cursor id")
		}
		return numericKey(n), nil
	case string:
		return stringKey(x), nil
	default:
		return cursorKey{}, errInvalidLimitOrCursor("invalid cursor id")
	}
}

func encodeCursor(key cursorKey, dir string) string {
	c := listCursor{Dir: dir}
	if key.numeric {
		c.ID = json.RawMessage(strconv.FormatUint(key.num, 10))
	} else {
		b, _ := json.Marshal(key.text)
		c.ID = b
	}
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func indexOfKey[T any](items []T, key func(T) cursorKey, want cursorKey) int {
	for i, item := range items {
		if key(item).equal(want) {
			return i
		}
	}
	return -1
}

// paginate slices an already-sorted, filtered list by limit and cursor, building links
// for surrounding pages; it validates the query first so bad input gets a 400.
func paginate[T any](r *http.Request, items []T, defLimit int, key func(T) cursorKey) (listPage[T], error) {
	limit, err := pageLimit(r, defLimit)
	if err != nil {
		return listPage[T]{}, err
	}
	cur, cursorID, err := decodeCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		return listPage[T]{}, err
	}

	start, end := 0, 0
	if cur == nil || cur.Dir == "" || cur.Dir == "next" {
		if cur != nil {
			if i := indexOfKey(items, key, cursorID); i >= 0 {
				start = i + 1
			}
		}
		end = min(start+limit, len(items))
	} else { // dir == "prev": the page ending just before the cursor's item
		end = len(items)
		if i := indexOfKey(items, key, cursorID); i >= 0 {
			end = i
		}
		start = max(0, end-limit)
	}

	data := make([]T, end-start)
	copy(data, items[start:end])

	q := cloneQuery(r.URL.Query())
	q.Set("limit", strconv.Itoa(limit))
	firstQS := cursorQS(q, "")
	nextQS := map[string]string{}
	prevQS := map[string]string{}
	var next, prev string
	if end < len(items) {
		c := encodeCursor(key(items[end-1]), "")
		nextQS = cursorQS(q, c)
		next = requestURL(r, nextQS)
	}
	if start > 0 {
		c := encodeCursor(key(items[start]), "prev")
		prevQS = cursorQS(q, c)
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

func cloneQuery(src url.Values) url.Values {
	out := make(url.Values, len(src))
	for k, values := range src {
		for _, v := range values {
			out.Add(k, v)
		}
	}
	return out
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
