package transport

import "testing"

func TestSecretName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"access_token": true, "auth_token[key]": true, "oauth_token": true, "upload_token": true,
		"Access-Token": true, "token": true, "secret_key": true, "api_secret": true, "client.secret": true,
		"password": true, "db_passwd": true, "passphrase": true, "credentials": true, "aws_credential": true,
		"access_key": true, "Access-Key": true, "next-cursor": false, "private_key": true, "Authorization": true,
		"tokens": false, "public_id": false, "tags": false, "timestamp": false, "signature": false,
		"next_cursor": false, "cursor": false, "notification_url": false, "token_url": false,
		"api_key": false, "key": false, "secretary": false, "": false,
	} {
		if got := SecretName(name); got != want {
			t.Errorf("SecretName(%q) = %v, want %v", name, got, want)
		}
	}
}
