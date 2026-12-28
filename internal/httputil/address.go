package httputil

import (
	"fmt"
	"net/url"
	"regexp"
)

// quotedText matches a piece of text that net/url quotes in its errors.
var quotedText = regexp.MustCompile(` ?"(?:[^"\\]|\\.)*"`)

// PrintableURL returns u without the user information, the query and the
// fragment. With a host, it keeps the path, and with it a token that is part of
// the path. Without one, the path is left out too, since a mistyped address has
// its login there. log.SanitizeURL isn't enough here: it keeps a user name given
// alone, and returns an address it can't parse unchanged.
func PrintableURL(u *url.URL) string {
	printable := url.URL{Scheme: u.Scheme, Host: u.Host}
	if u.Host != "" {
		printable.Path = u.Path
	}
	return printable.String()
}

// HideLogin takes an error as net/http returned it from making or sending a
// request, and returns it without the parts of the address that can hold a login
// or a token. A request that was sent keeps its *url.Error, so callers can still
// tell a transport fault by its type. Any other error, a wrapped one too, comes
// back unchanged.
func HideLogin(err error) error {
	urlErr, ok := err.(*url.Error)
	if !ok {
		return err
	}
	if urlErr.Op == "parse" {
		// The cause quotes the part of the address it stumbled over.
		cause := quotedText.ReplaceAllString(urlErr.Err.Error(), "")
		return fmt.Errorf("the address isn't a valid URL: %s", cause)
	}
	hidden := *urlErr
	hidden.URL = "address left out"
	if u, parseErr := url.Parse(urlErr.URL); parseErr == nil && u.Host != "" {
		hidden.URL = PrintableURL(u)
	}
	return &hidden
}
