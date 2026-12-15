package transport

import (
	"encoding/json"
	"strings"
)

// secretWords are the words that make a parameter name secret wherever they appear in it.
var secretWords = map[string]bool{
	"token": true, "secret": true, "password": true, "passwd": true, "passphrase": true,
	"credential": true, "credentials": true,
}

// secretNames are whole parameter names that are secret.
var secretNames = map[string]bool{
	"api_secret": true, "access_key": true, "private_key": true, "authorization": true,
}

// notSecretNames are names that would match but are not secret: the paging cursors.
var notSecretNames = map[string]bool{"next_cursor": true, "cursor": true}

// SecretName reports whether a request parameter with this name carries a secret (a token for
// a third-party add-on, a password), so its value is marked Pair.Secret: masked in dry runs,
// errors and echoed commands, and still sent unchanged. It is true when the lower-cased name,
// split on "_", "-", "[", "]" and ".", has a word in secretWords, or is one of secretNames;
// never for the paging cursors or a name ending in "_url" (notification_url). The signature
// is masked by the signing code, not here.
func SecretName(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	if n == "" || notSecretNames[n] || strings.HasSuffix(n, "_url") {
		return false
	}
	if secretNames[n] {
		return true
	}
	words := strings.FieldsFunc(n, func(r rune) bool { return strings.ContainsRune("_[].", r) })
	for _, w := range words {
		if secretWords[w] {
			return true
		}
	}
	return false
}

// MarkSecrets marks every pair whose name looks like a secret (SecretName) as Pair.Secret.
func MarkSecrets(pairs []Pair) {
	for i := range pairs {
		if SecretName(pairs[i].Key) {
			pairs[i].Secret = true
		}
	}
}

// SecretValues returns the string values of the top-level members of a JSON object whose
// names look like secrets (SecretName), for the caller to declare for masking: a raw JSON body
// is sent as it is, so its members are not pairs the transport can mark. Anything that is not
// a JSON object gives none.
func SecretValues(body []byte) []string {
	var doc map[string]json.RawMessage
	if len(body) == 0 || json.Unmarshal(body, &doc) != nil {
		return nil
	}
	var out []string
	for k, raw := range doc {
		var s string
		if SecretName(k) && json.Unmarshal(raw, &s) == nil && s != "" {
			out = append(out, s)
		}
	}
	return out
}
