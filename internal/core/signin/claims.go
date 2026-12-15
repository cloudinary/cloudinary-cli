package signin

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// Claims are the parts of an access token cld reads: when it expires and which account and user
// it is for. They are read without checking the signature: they decide when to refresh
// and where to file the sign-in, never whether anything is allowed; the API decides that.
type Claims struct {
	// Expires is exp; zero when absent.
	Expires time.Time
	// IssuedAt is iat; zero when absent.
	IssuedAt time.Time
	// AccountID and UserID are ext.account_id and ext.user_id.
	AccountID string
	UserID    string
	// Scopes is scp (a list or a space-separated string), space-separated.
	Scopes string
}

// ReadClaims reads the payload of a JWT (header.payload.signature, base64url). It reports
// false for anything that is not one; the token's text is never part of an error.
func ReadClaims(token string) (Claims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Claims{}, false
	}
	var doc struct {
		Exp *json.Number    `json:"exp"`
		Iat *json.Number    `json:"iat"`
		Scp json.RawMessage `json:"scp"`
		Ext struct {
			AccountID any `json:"account_id"`
			UserID    any `json:"user_id"`
		} `json:"ext"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return Claims{}, false
	}
	var c Claims
	if doc.Exp != nil {
		if n, err := doc.Exp.Float64(); err == nil && n > 0 {
			c.Expires = time.Unix(int64(n), 0)
		}
	}
	if doc.Iat != nil {
		if n, err := doc.Iat.Float64(); err == nil && n > 0 {
			c.IssuedAt = time.Unix(int64(n), 0)
		}
	}
	c.AccountID = idText(doc.Ext.AccountID)
	c.UserID = idText(doc.Ext.UserID)
	var list []string
	var one string
	switch {
	case json.Unmarshal(doc.Scp, &list) == nil:
		c.Scopes = strings.Join(list, " ")
	case json.Unmarshal(doc.Scp, &one) == nil:
		c.Scopes = one
	}
	return c, true
}

// idText is an ID claim as text: a string as is, a whole number in decimal, else "".
func idText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return jsonNumber(x)
		}
	}
	return ""
}

func jsonNumber(f float64) string {
	b, _ := json.Marshal(int64(f))
	return string(b)
}
