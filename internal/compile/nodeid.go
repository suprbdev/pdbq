package compile

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbq/internal/schema"
)

// Global identifiers and keyset cursors share one format: base64 of the JSON
// array ["TypeName", pk...]. They are decoded structurally (JSON) and never
// compared textually — jsonb's text rendering inserts spaces ("["Post", 1]")
// and that must stay harmless on both the Go and SQL side.

// nodeIDSQL renders the SQL expression producing a row's nodeId. The replace
// strips the newlines PostgreSQL's base64 encoder inserts every 76 chars
// (composite or uuid keys exceed that).
func nodeIDSQL(typeName string, t *introspect.Table, alias string) string {
	parts := []string{quoteLiteral(typeName) + "::text"}
	for _, col := range t.PrimaryKey.Columns {
		parts = append(parts, alias+"."+quoteIdent(col))
	}
	return fmt.Sprintf("replace(encode(convert_to(jsonb_build_array(%s)::text, 'UTF8'), 'base64'), E'\\n', '')",
		strings.Join(parts, ", "))
}

// decodeNodeID parses a nodeId into its type name and primary key values.
// UseNumber keeps int8 keys beyond 2^53 exact; numeric keys surface as
// json.Number and are passed to the driver as text.
func decodeNodeID(s string) (string, []any, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", nil, errUser("malformed nodeId")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var arr []any
	if err := dec.Decode(&arr); err != nil || len(arr) < 2 {
		return "", nil, errUser("malformed nodeId")
	}
	typeName, ok := arr[0].(string)
	if !ok || typeName == "" {
		return "", nil, errUser("malformed nodeId")
	}
	return typeName, arr[1:], nil
}

// cursorVal is a decoded pagination cursor: either a legacy/PK-less offset
// cursor ("o:<n>") or a keyset cursor (nodeId format).
type cursorVal struct {
	keyset   bool
	offset   int
	typeName string
	keys     []any
}

// decodeCursorVal accepts both cursor formats.
func decodeCursorVal(cur string) (cursorVal, error) {
	raw, err := base64.StdEncoding.DecodeString(cur)
	if err != nil {
		return cursorVal{}, errCursor("malformed cursor")
	}
	str := string(raw)
	if strings.HasPrefix(str, "o:") {
		n, err := decodeCursor(cur)
		if err != nil {
			return cursorVal{}, err
		}
		return cursorVal{offset: n}, nil
	}
	typeName, keys, err := decodeNodeID(cur)
	if err != nil {
		return cursorVal{}, errCursor("malformed cursor")
	}
	return cursorVal{keyset: true, typeName: typeName, keys: keys}, nil
}

// keyParam converts a decoded JSON key value into a driver parameter,
// applying column coercion (enums, jsonb) on top of json.Number handling.
func (s *stmt) keyParam(col *introspect.Column, v any) any {
	if n, ok := v.(json.Number); ok {
		return s.coerce(col, n.String())
	}
	return s.coerce(col, v)
}

// keyValue renders a decoded nodeId or cursor key value for column c: a
// bare parameter, or the codec expression for contrib-owned types (whose
// keys arrive in their JSON form: text, or an object for hstore).
func (s *stmt) keyValue(c *introspect.Column, v any) string {
	if s.contrib(c).Owned() {
		return s.valueExpr(c, s.keyParam(c, v))
	}
	return s.param(s.keyParam(c, v))
}

// rowNodeID decodes nodeID, the client's identifier of a row of t, into the
// row's primary key values. An identifier of another type is an error rather
// than a lookup by its key values.
func rowNodeID(built *schema.Built, t *introspect.Table, nodeID string) ([]any, error) {
	typeName, keys, err := decodeNodeID(nodeID)
	if err != nil {
		return nil, err
	}
	want := built.TypeForTable[t.Schema+"."+t.Name]
	if t.PrimaryKey == nil || typeName != want {
		return nil, errUser("nodeId does not identify a row of type %s", want)
	}
	if len(keys) != len(t.PrimaryKey.Columns) {
		return nil, errUser("nodeId has %d key values, want %d", len(keys), len(t.PrimaryKey.Columns))
	}
	return keys, nil
}

// nodeIDConds builds the conditions selecting the row of t at alias that
// nodeID, a nodeId argument or input value, identifies.
func (s *stmt) nodeIDConds(t *introspect.Table, nodeID any, alias string) ([]string, error) {
	id, _ := nodeID.(string)
	keys, err := rowNodeID(s.c.Built, t, id)
	if err != nil {
		return nil, err
	}
	return s.keyCondsFromValues(t, t.PrimaryKey.Columns, keys, alias)
}

// keyCondsFromValues builds `alias."col" = $n` for decoded key values.
func (s *stmt) keyCondsFromValues(t *introspect.Table, cols []string, vals []any, alias string) ([]string, error) {
	if len(cols) != len(vals) {
		return nil, errUser("nodeId has %d key values, want %d", len(vals), len(cols))
	}
	conds := make([]string, 0, len(cols))
	for i, cn := range cols {
		c := t.Column(cn)
		if c == nil {
			return nil, fmt.Errorf("compile: unknown key column %q", cn)
		}
		conds = append(conds, fmt.Sprintf("%s.%s %s %s", alias, quoteIdent(cn), s.contrib(c).Operator("="), s.keyValue(c, vals[i])))
	}
	return conds, nil
}
