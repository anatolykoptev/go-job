package httputil

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// unparseable is logged in place of a URL that does not parse or has no host,
// so the raw value (which may still hold a key) is never written out.
const unparseable = "<unparseable>"

// ForLog returns scheme://host[:port] of raw, with path, query, fragment and
// userinfo removed. Log lines use it so a credential carried in a URL (an API
// key in the path or query, a webhook token) never reaches a log.
func ForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return unparseable
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// urlToken matches a URL-looking token in free text, including the quoted URL
// net/http embeds in a *url.Error (`Post "https://host/KEY": dial tcp ...`). It
// stops at whitespace, quotes, angle brackets and a backslash (an escaped quote)
// and deliberately not at ")" or "]": a key holding one must not leak its tail
// (an IPv6 host "[::1]" must not cut the token before the path either).
var urlToken = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"\\]+`)

// redactURLErrors rewrites, in msg, the quoted request URL of every *url.Error
// in err's chain. net/http prints it as %q, and it is a structured field, so
// it is replaced exactly even when it holds an apostrophe or no scheme (a
// relative URL), which the text scrub below cannot delimit.
func redactURLErrors(err error, msg string) string {
	for e := err; e != nil; {
		var ue *url.Error
		if !errors.As(e, &ue) {
			break
		}
		if ue.URL != "" {
			msg = strings.ReplaceAll(msg, strconv.Quote(ue.URL), strconv.Quote(ForLog(ue.URL)))
		}
		e = ue.Err
	}
	return msg
}

// redactedError carries the redacted text of an error and keeps the original
// reachable through Unwrap, so errors.Is and errors.As still work.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// RedactText returns s with every URL in it reduced by [ForLog]. It is for
// log values that may repeat a URL, such as an error message or a document
// reference. Text without a URL comes back unchanged.
func RedactText(s string) string {
	return urlToken.ReplaceAllStringFunc(s, ForLog)
}

// RedactErr returns err with every URL in its text reduced by [ForLog]. Log
// sites use it for an error value (slog.Any("err", httputil.RedactErr(err))):
// net/http's *url.Error, and anything wrapping it, repeats the full request URL
// in its text, which holds the key when the key rides in the URL.
//
// The result is for logging only. It unwraps to the original, so errors.Is and
// errors.As keep working, and callers keep returning the original error. A nil
// err gives nil. An error whose text redaction would not change (no URL, or only
// scheme://host URLs) is returned as the same value, so RedactErr is idempotent.
func RedactErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	clean := RedactText(redactURLErrors(err, msg))
	if clean == msg {
		return err
	}
	return &redactedError{msg: clean, err: err}
}
