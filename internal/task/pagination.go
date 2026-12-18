package task

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

// defaultListLimit is the page size applied when a caller passes a cursor
// without a limit. It is documented in schemas/list_tasks.json: a client that
// follows next_cursor always gets a bounded page unless it asks for every row
// by omitting both cursor and limit.
const defaultListLimit = 50

// listCursorVersion pins the opaque list_tasks cursor wire format. Bumping it
// makes old cursors fail as invalid input instead of being misread, which is
// the stable-across-releases behaviour expected of an opaque token.
const listCursorVersion = 1

// listCursor is the keyset position a page resumes after: the last row's
// (created_at, id) in the listing's created_at DESC, id DESC order. CreatedAt
// is the exact stored text, and ID is the tie-break half of that order, so the
// walk neither skips nor repeats rows even when several tasks share a
// timestamp.
type listCursor struct {
	Version   int    `json:"v"`
	CreatedAt string `json:"created_at"`
	ID        string `json:"id"`
}

// encodeListCursor renders one row's keyset position as an opaque cursor.
// createdAtText must be the stored created_at text (store.Task.CreatedAtText),
// so the resume predicate compares exactly what the ORDER BY sorts on.
func encodeListCursor(createdAtText, id string) string {
	raw, err := json.Marshal(listCursor{
		Version:   listCursorVersion,
		CreatedAt: createdAtText,
		ID:        id,
	})
	if err != nil {
		// A struct of ints and strings cannot fail to marshal; an empty
		// cursor is treated as "no more pages" rather than crashing a
		// listing over an internal encoding fault.
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeListCursor validates an opaque cursor strictly: anything that is not
// a v1 payload naming a parseable created_at and a non-empty id is invalid
// input, never a partial or guessed position.
func decodeListCursor(cursor string) (listCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return listCursor{}, contract.WrapErr(contract.ErrInvalidInput, err, "invalid cursor")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c listCursor
	if err := dec.Decode(&c); err != nil {
		return listCursor{}, contract.WrapErr(contract.ErrInvalidInput, err, "invalid cursor")
	}
	if c.Version != listCursorVersion {
		return listCursor{}, contract.Wrap(contract.ErrInvalidInput, "unsupported cursor version %d", c.Version)
	}
	if c.ID == "" {
		return listCursor{}, contract.Wrap(contract.ErrInvalidInput, "invalid cursor: empty id")
	}
	if _, err := time.Parse(time.RFC3339Nano, c.CreatedAt); err != nil {
		return listCursor{}, contract.WrapErr(contract.ErrInvalidInput, err, "invalid cursor")
	}
	return c, nil
}
