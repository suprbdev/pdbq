package exec

import (
	"bytes"
	"encoding/json"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbq/internal/compile"
)

// TruncatedExtension is the key of the response's extensions listing the
// plain lists cut at the page-size cap, as [Truncation] values.
const TruncatedExtension = "truncated"

// Truncation reports a list in the response (a set-returning function's or a
// table's, schema.FieldMeta.List) that there were more rows for: the request
// did not size the list with first, and it holds only Limit of them.
type Truncation struct {
	Path  ast.Path `json:"path"`
	Limit int      `json:"limit"`
}

// AddTruncations appends list to the truncated entry of r's extensions.
func (r *Result) AddTruncations(list ...Truncation) {
	if len(list) == 0 {
		return
	}
	if r.Extensions == nil {
		r.Extensions = map[string]any{}
	}
	prev, _ := r.Extensions[TruncatedExtension].([]Truncation)
	r.Extensions[TruncatedExtension] = append(prev, list...)
}

// Truncations returns the lists reported by r's extensions.
func (r *Result) Truncations() []Truncation {
	list, _ := r.Extensions[TruncatedExtension].([]Truncation)
	return list
}

// fieldValue is the outcome of one root field.
type fieldValue struct {
	raw json.RawMessage
	// truncated reports the lists of raw cut at the page-size cap.
	truncated []Truncation
}

// setField stores v as the value of the response key and reports its
// truncated lists.
func (r *Result) setField(key string, v fieldValue) {
	r.Set(key, v.raw)
	r.AddTruncations(v.truncated...)
}

// removeCutMarks returns raw, the value of the root field alias, without the
// compile.CutMark items ending its lists that were cut at limit, and one
// Truncation per list. raw is valid JSON as PostgreSQL wrote it.
func removeCutMarks(raw []byte, alias string, limit int) ([]byte, []Truncation) {
	mark := []byte(compile.CutMark)
	if !bytes.Contains(raw, mark) {
		return raw, nil
	}
	type level struct {
		array bool
		index int
		key   []byte
		comma int
	}
	var (
		levels []level
		found  []Truncation
		out    = make([]byte, 0, len(raw))
		copied int
	)
	for i := 0; i < len(raw); i++ {
		var top *level
		if len(levels) > 0 {
			top = &levels[len(levels)-1]
		}
		switch raw[i] {
		case '"':
			start := i + 1
			for i++; i < len(raw) && raw[i] != '"'; i++ {
				if raw[i] == '\\' {
					i++
				}
			}
			if top != nil && !top.array && top.key == nil && i < len(raw) {
				top.key = raw[start:i]
			}
		case '{':
			if top != nil && top.array && top.index > 0 && bytes.HasPrefix(raw[i:], mark) {
				path := ast.Path{ast.PathName(alias)}
				for _, l := range levels[:len(levels)-1] {
					if l.array {
						path = append(path, ast.PathIndex(l.index))
					} else {
						path = append(path, ast.PathName(l.key))
					}
				}
				found = append(found, Truncation{Path: path, Limit: limit})
				out = append(out, raw[copied:top.comma]...)
				i += len(mark) - 1
				copied = i + 1
				continue
			}
			levels = append(levels, level{})
		case '[':
			levels = append(levels, level{array: true})
		case '}', ']':
			if len(levels) > 0 {
				levels = levels[:len(levels)-1]
			}
		case ',':
			if top != nil {
				top.index++
				top.key = nil
				top.comma = i
			}
		}
	}
	return append(out, raw[copied:]...), found
}
