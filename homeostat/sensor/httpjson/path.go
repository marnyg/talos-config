// The path language: how a binding says which numbers of a JSON answer
// it wants, without a dependency and without code per API (loops are
// declared by decision, not by deploy).
//
// A path is segments split on "." (outside brackets):
//
//	key        a member of an object (a number is also tried as a key)
//	3, -1      an element of an array (negative counts from the end)
//	*          every element of an array, every member of an object
//	[k=v]      keep array elements (or the object itself) whose member k
//	           reads as v; "accounts[k=v]" is short for "accounts.[k=v]"
//	[k!=v]     keep the objects [k=v] would drop: member k reads as
//	           something else, or is absent
//
// Filters chain: "runs[status=completed][conclusion!=success]" is
// "runs.[status=completed].[conclusion!=success]", every one must hold.
//
// Evaluation fans out: each segment maps every current node to zero or
// more nodes. A node a segment does not fit is dropped, not an error;
// what is left at the end are the matches.

package httpjson

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type stepKind int

const (
	stepKey stepKind = iota
	stepAll
	stepFilter
)

type step struct {
	kind   stepKind
	key    string // stepKey: the key; stepFilter: the member compared
	idx    int    // stepKey: the index, when isIdx
	isIdx  bool
	value  string // stepFilter: the text it must read as
	number *float64
	not    bool // stepFilter: keep what does not read as value
}

type path []step

// parsePath compiles an expression; the empty string is the root.
func parsePath(expr string) (path, error) {
	if expr == "" {
		return nil, nil
	}
	var segs []string
	depth, start := 0, 0
	for i, c := range expr {
		switch c {
		case '[':
			depth++
		case ']':
			depth--
		case '.':
			if depth == 0 {
				segs = append(segs, expr[start:i])
				start = i + 1
			}
		}
	}
	segs = append(segs, expr[start:])
	var p path
	for i, s := range segs {
		// "name[k=v][j=w]" is sugar for "name.[k=v].[j=w]".
		parts := []string{s}
		if j := strings.IndexByte(s, '['); j >= 0 && strings.HasSuffix(s, "]") {
			parts = nil
			if j > 0 {
				parts = append(parts, s[:j])
			}
			parts = append(parts, filters(s[j:])...)
		}
		for _, part := range parts {
			st, err := parseStep(part)
			if err != nil {
				return nil, fmt.Errorf("path %q: segment %d: %w", expr, i+1, err)
			}
			p = append(p, st)
		}
	}
	return p, nil
}

// filters splits "[a=1][b!=2]" into "[a=1]" and "[b!=2]". A piece that
// is not one bracketed filter is kept whole for parseStep to refuse.
func filters(s string) []string {
	var out []string
	for s != "" {
		end := strings.Index(s, "][")
		if end < 0 {
			return append(out, s)
		}
		out, s = append(out, s[:end+1]), s[end+1:]
	}
	return out
}

func parseStep(s string) (step, error) {
	switch {
	case s == "":
		return step{}, fmt.Errorf("empty")
	case s == "*":
		return step{kind: stepAll}, nil
	case strings.HasPrefix(s, "["):
		inner, ok := strings.CutSuffix(s[1:], "]")
		k, v, eq := strings.Cut(inner, "=")
		not := strings.HasSuffix(k, "!")
		k = strings.TrimSuffix(k, "!")
		if !ok || !eq || k == "" || strings.ContainsAny(inner, "[]") {
			return step{}, fmt.Errorf("want [key=value] or [key!=value]")
		}
		st := step{kind: stepFilter, key: k, value: v, not: not}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			st.number = &f
		}
		return st, nil
	case strings.ContainsAny(s, "[]="):
		return step{}, fmt.Errorf("stray bracket or '='")
	}
	st := step{kind: stepKey, key: s}
	if n, err := strconv.Atoi(s); err == nil {
		st.idx, st.isIdx = n, true
	}
	return st, nil
}

// eval returns every node the path reaches from root, in document
// order (object members in key order, so that "*" is deterministic).
func (p path) eval(root any) []any {
	cur := []any{root}
	for _, st := range p {
		var next []any
		for _, n := range cur {
			next = append(next, st.apply(n)...)
		}
		cur = next
	}
	return cur
}

func (st step) apply(n any) []any {
	switch st.kind {
	case stepAll:
		switch v := n.(type) {
		case []any:
			return v
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			out := make([]any, len(keys))
			for i, k := range keys {
				out[i] = v[k]
			}
			return out
		}
	case stepFilter:
		switch v := n.(type) {
		case []any:
			var out []any
			for _, e := range v {
				if st.keeps(e) {
					out = append(out, e)
				}
			}
			return out
		case map[string]any:
			if st.keeps(v) {
				return []any{v}
			}
		}
	case stepKey:
		switch v := n.(type) {
		case map[string]any:
			if e, ok := v[st.key]; ok {
				return []any{e}
			}
		case []any:
			i := st.idx
			if i < 0 {
				i += len(v)
			}
			if st.isIdx && i >= 0 && i < len(v) {
				return []any{v[i]}
			}
		}
	}
	return nil
}

// keeps reports whether n is an object whose member st.key reads as
// st.value (the same text, or the same number) — or, for [k!=v], an
// object whose member does not. A non-object is never kept.
func (st step) keeps(n any) bool {
	o, ok := n.(map[string]any)
	if !ok {
		return false
	}
	return st.matches(o) != st.not
}

func (st step) matches(o map[string]any) bool {
	m, ok := o[st.key]
	if !ok {
		return false
	}
	if f, ok := m.(float64); ok && st.number != nil {
		return f == *st.number
	}
	t, ok := scalarText(m)
	return ok && t == st.value
}

// scalarText is how a JSON scalar reads in a filter or an equals:.
func scalarText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(v), true
	case nil:
		return "null", true
	}
	return "", false
}
