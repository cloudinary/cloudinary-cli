package cldurl

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const authTokenName = "__cld_token__"

var upperPercentRE = regexp.MustCompile(`%[0-9A-F]{2}`)

// generateAuthToken is auth_token.generate: the __cld_token__ query parameter,
// an HMAC-SHA256 over the token's parts with the hex key.
func generateAuthToken(p map[string]any) (string, error) {
	startTime, err := ensureInt(p["start_time"], "start_time")
	if err != nil {
		return "", err
	}
	duration, err := ensureInt(p["duration"], "duration")
	if err != nil {
		return "", err
	}
	expiration, err := ensureInt(p["expiration"], "expiration")
	if err != nil {
		return "", err
	}
	url, acl, ip, key := p["url"], p["acl"], p["ip"], p["key"]
	tokenName := any(authTokenName)
	if v, ok := p["token_name"]; ok {
		tokenName = v
	}

	if expiration == nil {
		if duration == nil {
			return "", errPy("auth_token needs an expiration or a duration",
				"Add expiration or duration to auth_token")
		}
		start := startTime
		if start == nil {
			start = time.Now().Unix()
		}
		s, ok1 := pyInt(start)
		d, ok2 := pyInt(duration)
		if !ok1 || !ok2 {
			return "", errType("auth_token start_time and duration", "integers")
		}
		expiration = s + d
	}
	if url == nil && acl == nil {
		return "", errPy("auth_token needs an acl or a URL", "Add acl to auth_token")
	}

	var parts []string
	if ip != nil {
		s, ok := ip.(string)
		if !ok {
			return "", errType("auth_token ip", "a string")
		}
		parts = append(parts, "ip="+s)
	}
	if startTime != nil {
		n, ok := pyInt(startTime)
		if !ok {
			return "", errType("auth_token start_time", "an integer")
		}
		parts = append(parts, "st="+strconv.FormatInt(n, 10))
	}
	exp, ok := pyInt(expiration)
	if !ok {
		return "", errType("auth_token expiration", "an integer")
	}
	parts = append(parts, "exp="+strconv.FormatInt(exp, 10))
	if acl != nil {
		items := []any{acl}
		if list, ok := acl.([]any); ok {
			items = list
		} else if list, ok := acl.([]string); ok {
			items = buildArray(list)
		}
		escaped := make([]any, len(items))
		for i, a := range items {
			s, ok := a.(string)
			if !ok {
				return "", errType("auth_token acl", "a string or a list of strings")
			}
			escaped[i] = escapeToLower(s)
		}
		joined, _ := joinStrings(escaped, "!", "auth_token acl")
		parts = append(parts, "acl="+joined)
	}
	toSign := append([]string(nil), parts...)
	if url != nil && acl == nil {
		s, ok := url.(string)
		if !ok {
			return "", errType("auth_token url", "a string")
		}
		toSign = append(toSign, "url="+escapeToLower(s))
	}
	keyStr, ok := key.(string)
	if !ok {
		return "", errType("auth_token key", "a hex string")
	}
	binKey, err := hex.DecodeString(keyStr)
	if err != nil {
		return "", errPy("auth_token key is not hex", "Pass the auth token key as an even-length hex string")
	}
	mac := hmac.New(sha256.New, binKey)
	mac.Write([]byte(strings.Join(toSign, "~")))
	parts = append(parts, "hmac="+hex.EncodeToString(mac.Sum(nil)))
	return pyStr(tokenName) + "=" + strings.Join(parts, "~"), nil
}

// ensureInt is auth_token._ensure_int: integers and false values pass
// through; anything else must convert with int().
func ensureInt(v any, name string) (any, error) {
	if isIntLiteral(v) || !truthy(v) {
		return v, nil
	}
	n, ok := pyInt(v)
	if !ok {
		return nil, errPy("auth_token "+name+" must be an integer", "Pass "+name+" as whole seconds")
	}
	return n, nil
}

// escapeToLower is auth_token._escape_to_lower.
func escapeToLower(s string) string {
	escaped := smartEscape(s, unsafeAuthToken)
	return upperPercentRE.ReplaceAllStringFunc(escaped, strings.ToLower)
}
