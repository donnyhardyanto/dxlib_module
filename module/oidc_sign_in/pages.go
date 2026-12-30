package oidc_sign_in

import (
	"html"
	"io"
	"net/http"
)

func pageHeaders(w http.ResponseWriter) {
	http.SetCookie(w, cookie("", -1))
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	// The address of this page holds the code and the state.
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}

// WriteContinue answers a finished sign-in: a small page that opens returnPath. It is not a redirect, because the
// session cookie is SameSite=Strict and a browser does not send it along a redirect that began at the provider. A page
// of the own site that opens the next one does send it. Set the session cookie on w first.
func (s *SignIn) WriteContinue(w http.ResponseWriter, returnPath string) error {
	p, err := checkReturnPath(returnPath)
	if err != nil {
		return err
	}
	pageHeaders(w)
	p = html.EscapeString(p)
	_, err = io.WriteString(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>Signed in</title><meta http-equiv="refresh" content="0;url=`+p+
		`"></head><body><p>You are signed in. <a href="`+p+`">Continue</a></p></body></html>`)
	return err
}

// WriteRefused answers every sign-in that did not pass: status 401 and one fixed page. It takes no reason on purpose, so
// the browser cannot tell an unknown user from one who is not active or is linked to another identity.
func (s *SignIn) WriteRefused(w http.ResponseWriter) error {
	pageHeaders(w)
	w.WriteHeader(http.StatusUnauthorized)
	_, err := io.WriteString(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>Sign-in refused</title></head><body><p>The sign-in was not accepted. Try again, or ask the administrator of this service.</p></body></html>`)
	return err
}
