package jsserve

import (
	"mime"
	"net/http"
	"strings"
)

// A request that changes something has to say it is JSON.
//
// A browser lets any page send a POST to any site, with that site's cookies,
// as long as it is a request an HTML form could send: a body of text/plain,
// application/x-www-form-urlencoded or multipart/form-data. Such a request
// reaches the server and runs before the browser decides whether the page
// may read the answer. A text/plain form whose one field is named
// `{"email":"a@x","code":"123456","pad":"` and valued `"}` sends a body that
// parses as JSON. Sent to /_auth/verify-code with a code for the attacker's
// own address, it signs the visitor's browser into the attacker's account,
// replacing their session cookie (login CSRF). The same body reaches any
// service from a sibling subdomain, whose requests are same-site and so
// carry the SameSite=Lax session cookie. (S3 in
// docs/security-review-2026-12-03.md.)
//
// A form cannot send Content-Type: application/json. Another origin can
// only send it with fetch, and then the browser first asks the server (a
// CORS preflight), which this server never approves. So every request that
// can change something must carry that header, with a body or without one
// (sign-out, a DELETE): that alone keeps every other origin out, sibling
// subdomains included. A request the browser marks Sec-Fetch-Site:
// cross-site is refused as well. Pages cannot set that header, so it turns
// away a cross-site request even from a browser that would let one through
// some other way.
//
// GET and HEAD are not checked: they change nothing (the compiler keeps a
// GET service read-only, docs/mar.md 4.4).
//
// A request that carries its session as `Authorization: Bearer <token>`
// passes without the header. A browser adds an Authorization header on its
// own only for the schemes it can answer a 401 with (Basic, Digest, NTLM,
// Negotiate), never Bearer; a form cannot set one; and a page on another
// origin can only set one through fetch, after the same preflight. The
// iPhone app sends one on every request once signed in, so an app built
// with an earlier Mar, whose sign-out and body-less DELETEs carry no
// Content-Type, keeps working against this server.
//
// The framework's own clients send the header on every such request:
// Service.call, Http.post to the app's own server and the Auth commands in
// runtime.js and in the iOS runtime (MarHTTP.swift), and the admin panel,
// whose sign-in goes through runtime.js.

// refuseUnsafeWrite answers a request that can change something when it
// neither says it is JSON nor carries a bearer token, or when the browser
// marks it cross-site, and reports whether it did. The error bodies have the shape of every other
// framework error, {"error": "code"}.
func refuseUnsafeWrite(w http.ResponseWriter, r *http.Request) bool {
	status, code := WriteRefusal(r)
	if status == 0 {
		return false
	}
	writeAuthError(w, status, code)
	return true
}

// WriteRefusal is the rule refuseUnsafeWrite applies: the status and error
// code a request is refused with, or 0 and "" when it may go on. Exported so
// the iOS runtime's tests hold the phone's requests to the same rule.
func WriteRefusal(r *http.Request) (status int, code string) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return 0, ""
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return http.StatusForbidden, "cross_site_request"
	}
	if !saysJSON(r.Header.Values("Content-Type")) && bearerToken(r) == "" {
		return http.StatusUnsupportedMediaType, "json_required"
	}
	return 0, ""
}

// saysJSON reports whether a request's Content-Type headers are exactly one,
// naming application/json, with any parameters (charset=utf-8).
func saysJSON(values []string) bool {
	if len(values) != 1 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(values[0])
	return err == nil && mediaType == "application/json"
}

// jsonWrites puts refuseUnsafeWrite in front of a handler.
func jsonWrites(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if refuseUnsafeWrite(w, r) {
			return
		}
		next(w, r)
	}
}
