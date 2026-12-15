package compat

import (
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// runUtils runs a utils method: it builds the result locally with the configuration's
// credentials and sends nothing. The result is one record, method and result (the URL or
// signature); with no machine flag only the value is printed, as the old CLI printed it. A
// verification that holds prints True; one that fails is AUTH_INVALID (the old CLI exited 1
// and printed nothing). The result is the data asked for, so it is not masked, as `cld url
// --sign` prints its URL; an API secret given on the command line (api_sign_request) is.
func runUtils(rc *runctx.Context, inv Invocation) (output.Result, error) {
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	opts := BuildOptions{
		CloudName: creds.CloudName, Now: rc.Now,
		APIKey: creds.APIKey, APISecret: creds.APISecret, APIHost: apiHostOption(creds),
		SignatureAlgorithm: creds.Options["signature_algorithm"],
		Delivery:           utilsDelivery(creds),
		NeedSecret: func(what string) error {
			return config.NeedsSecret(creds, what, "")
		},
	}
	plan, err := Build(inv, opts)
	if err != nil {
		return output.Result{}, err
	}
	for _, s := range plan.Secrets {
		rc.DeclareSecret(s)
	}
	if !plan.LocalOnly {
		return output.Result{}, clierr.New(clierr.Internal, "cld utils "+inv.Method+" built no result.")
	}
	if plan.Verified != nil {
		if !*plan.Verified {
			msg := "The signature does not match (cld utils " + inv.Method + ")."
			if inv.Method == "verify_notification_signature" {
				msg = "The signature does not match, or the notification is older than valid_for (cld utils " + inv.Method + ")."
			}
			e := clierr.New(clierr.AuthInvalid, msg)
			e.Fix = "Check the values and the signature, and that the configuration is the cloud that signed them."
			return output.Result{}, e
		}
		res := output.Object(output.NewRecord(fieldResult,
			output.Field{Name: fieldMethod, Value: inv.Method},
			output.Field{Name: fieldResult, Value: true}))
		res.Text = []byte("True\n")
		res.Outcome = "The signature matches."
		return res, nil
	}
	res := output.Object(output.NewRecord(fieldResult,
		output.Field{Name: fieldMethod, Value: inv.Method},
		output.Field{Name: fieldResult, Value: plan.LocalOutput}))
	res.IDDefault = true
	res.Outcome = "cld utils " + inv.Method + ": built locally; nothing was sent."
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return res, nil
}

// apiHostOption is the configuration's upload_prefix, "" when it sets none.
func apiHostOption(creds config.Credentials) string {
	return creds.Options["upload_prefix"]
}

// utilsDelivery is the delivery configuration of cloudinary_url: as `cld url` reads it, except
// that secure stays unset unless the configuration sets it, as the SDK's (so the URL is http, as
// the old CLI printed it), and the secret is added only to sign.
func utilsDelivery(creds config.Credentials) cldurl.Config {
	cfg := assets.DeliveryConfig(creds)
	cfg.APISecret = ""
	if _, ok := creds.Options["secure"]; !ok {
		cfg.Secure = nil
	}
	return cfg
}
