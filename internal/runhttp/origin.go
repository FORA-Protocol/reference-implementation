package runhttp

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
)

// CheckHTTPSOriginSetting refuses a setting whose value is not an https origin
// (helpers.CheckHTTPSOrigin): https, a lowercase host, a port only when it is
// not 443, and nothing else, so no path and no credentials. A URL's credentials
// would become an Authorization header on every call made to it.
//
// The error names the setting and the rule, never the value: a refused value
// may carry a password, and a boot error is written to the log. The SDK's own
// error quotes the value, so it is not wrapped.
func CheckHTTPSOriginSetting(name, value string) error {
	if err := helpers.CheckHTTPSOrigin(value); err != nil {
		return fmt.Errorf("%s must be an https origin, https://host or https://host:port "+
			"with a lowercase host, no path, no credentials and no :443", name)
	}
	return nil
}

// EnvHTTPSOrigin reads the setting name, trimmed, and refuses it unless it is
// an https origin (CheckHTTPSOriginSetting). When the setting is unset or holds
// only whitespace, fallback is used, and a refusal names
// "<name> (default <fallbackName>)", so an operator who never set name sees
// the setting, or the template, the default came from. That holds when
// fallback itself is empty. With fallbackName "" there is no default, and the
// setting is required.
func EnvHTTPSOrigin(name, fallback, fallbackName string) (string, error) {
	origin, setting := EnvTrimmed(name), name
	if origin == "" && fallbackName != "" {
		origin, setting = fallback, name+" (default "+fallbackName+")"
	}
	if err := CheckHTTPSOriginSetting(setting, origin); err != nil {
		return "", err
	}
	return origin, nil
}

// HTTPSOriginOfSetting is the https origin of a setting that holds a URL: its
// scheme and host, lowercased. The setting is refused when it is not a URL,
// when it carries credentials, or when its origin is not an https origin, with
// an error that names the setting and never the value, for the reason
// CheckHTTPSOriginSetting gives.
func HTTPSOriginOfSetting(name, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("%s is not a URL", name)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s must not carry credentials", name)
	}
	origin := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	if err := CheckHTTPSOriginSetting("the origin of "+name, origin); err != nil {
		return "", err
	}
	return origin, nil
}
