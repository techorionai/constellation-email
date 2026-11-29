package queries

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// Operations that a page token can belong to. They are the operation IDs of the
// contract. A token of one operation does not work for another operation.
const (
	OpTemplatesList    = "Templates_list"
	OpSenderRulesList  = "SenderRules_list"
	OpSuppressionsList = "Suppressions_list"
	OpMessagesList     = "Messages_list"
	OpInboundList      = "InboundMessages_list"
)

// checkBytes is the length of the check value at the end of a token.
const checkBytes = 6

// MaxPageTokenLength is the largest length of a page token. The service refuses
// a longer token before the decode.
const MaxPageTokenLength = 512

var errPageToken = errors.New("the page token is not valid")

// position is the position after the last item of a page.
type position struct {
	CreatedAt time.Time
	ID        string
}

// pageTokenBody is the content of a page token: the operation, the filters of
// the operation, and the position after the last item. A filter that the request
// does not use is not in the token.
type pageTokenBody struct {
	Op      string `json:"op"`
	Created string `json:"c"`
	ID      string `json:"i"`
	App     string `json:"a,omitempty"`
	Reason  string `json:"r,omitempty"`
	Status  string `json:"s,omitempty"`
	From    string `json:"f,omitempty"`
	To      string `json:"t,omitempty"`
}

// filters are the filters of a list that a token has.
type filters struct {
	App    string
	Reason string
	Status string
	From   string
	To     string
}

// encodePageToken makes an opaque token. The token ends with a short check
// value, so that a changed token is easy to find. The value is no protection
// against a caller that makes a token of its own: such a token only moves the
// position in the list that the caller can read.
func encodePageToken(op string, f filters, p position) string {
	body, err := json.Marshal(pageTokenBody{
		Op: op, Created: p.CreatedAt.UTC().Format(time.RFC3339Nano), ID: p.ID, App: f.App, Reason: f.Reason, Status: f.Status, From: f.From, To: f.To,
	})
	if err != nil {
		// The body has strings only.
		panic(err)
	}
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(append(body, sum[:checkBytes]...))
}

// decodePageToken reads a token. It returns an error for a token that is longer
// than MaxPageTokenLength, that is not valid, that has another operation, that
// has other filters than f, or that was changed.
func decodePageToken(op string, f filters, token string) (position, error) {
	if len(token) > MaxPageTokenLength {
		return position{}, errPageToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) <= checkBytes {
		return position{}, errPageToken
	}
	body, check := raw[:len(raw)-checkBytes], raw[len(raw)-checkBytes:]
	sum := sha256.Sum256(body)
	if subtle.ConstantTimeCompare(sum[:checkBytes], check) != 1 {
		return position{}, errPageToken
	}
	var b pageTokenBody
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || b.Op != op || b.App != f.App || b.Reason != f.Reason || b.Status != f.Status || b.From != f.From || b.To != f.To {
		return position{}, errPageToken
	}
	created, err := time.Parse(time.RFC3339Nano, b.Created)
	if err != nil || !validUUID(b.ID) {
		return position{}, errPageToken
	}
	return position{CreatedAt: created, ID: b.ID}, nil
}

// validUUID tells whether s is a UUID in lower case text form.
func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
