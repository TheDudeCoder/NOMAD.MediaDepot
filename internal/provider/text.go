package provider

import (
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Strings decodes a JSON field that may be missing, a scalar or a list of
// scalars. Both the Internet Archive and the Library of Congress need this.
type Strings []string

// UnmarshalJSON never fails on odd shapes; it skips what it cannot use.
func (s *Strings) UnmarshalJSON(data []byte) error {
	var v any
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	*s = nil
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	for _, e := range list {
		text := ""
		switch e := e.(type) {
		case string:
			text = e
		case json.Number:
			text = e.String()
		case bool:
			text = strconv.FormatBool(e)
		}
		if strings.TrimSpace(text) != "" {
			*s = append(*s, text)
		}
	}
	return nil
}

// First returns the first value or "".
func (s Strings) First() string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// True reports whether the field is a true flag.
func (s Strings) True() bool {
	return strings.EqualFold(s.First(), "true") || s.First() == "1"
}

// Int returns the leading digits of the first value, or 0.
func (s Strings) Int() int64 {
	text := s.First()
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	n, _ := strconv.ParseInt(text[:end], 10, 64)
	return n
}

var (
	htmlBreak = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li)\b[^>]*>`)
	htmlTag   = regexp.MustCompile(`<[^>]*>`)
	year      = regexp.MustCompile(`\b(1[89]\d\d|20\d\d)\b`)
)

// PlainText removes markup from source text and limits its length in runes.
// The result is still untrusted and must be escaped when rendered.
func PlainText(s string, limit int) string {
	s = html.UnescapeString(htmlTag.ReplaceAllString(htmlBreak.ReplaceAllString(s, "\n"), ""))
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return s
}

// ParseYear finds a plausible year in text, or returns 0.
func ParseYear(text string) int {
	n, _ := strconv.Atoi(year.FindString(text))
	return n
}

// Terms splits user input into plain words. No punctuation with a meaning in
// any query language survives.
func Terms(text string) []string {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\'' && r != '’' && r != '-'
	})
	var terms []string
	for _, w := range words {
		if w = strings.Trim(w, "'’-"); w != "" && len(terms) < 20 {
			terms = append(terms, w)
		}
	}
	return terms
}
