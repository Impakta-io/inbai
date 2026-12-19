// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// authorizeBodyLimit bounds the POST /oauth/authorize form: the request parameters, a form
// token, and a code. The route needs no credential.
const authorizeBodyLimit = 16 << 10

// maxState is the longest state accepted. A longer one cannot be sent back, so it is refused
// on the page and not by a redirect.
const maxState = 1000

// authorizeParams are the authorization request parameters, in the order the form token binds them.
var authorizeParams = []string{"response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "resource", "scope"}

// authorizeRequest is one authorization request, read from the query of GET /oauth/authorize
// or the form of POST /oauth/authorize. A missing parameter is empty.
type authorizeRequest struct {
	values map[string]string
}

func (a authorizeRequest) get(name string) string { return a.values[name] }

// fields are the parameters in authorizeParams order, for the form token.
func (a authorizeRequest) fields() []string {
	out := make([]string, len(authorizeParams))
	for i, name := range authorizeParams {
		out[i] = a.values[name]
	}
	return out
}

// pageField is one hidden form field.
type pageField struct {
	Name  string
	Value string
}

// signInPage is what the sign-in template shows. ClientHost is empty for a registered client.
// The page never shows a name the client chose.
type signInPage struct {
	Message      string
	Form         bool
	Action       string
	ClientHost   string
	ServerHost   string
	RedirectHost string
	Fields       []pageField
	// Continue is where the page sends the person on by itself, after a sign-in.
	Continue string
}

var signInTemplate = template.Must(template.New("signin").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
{{- if .Continue}}
<meta http-equiv="refresh" content="0;url={{.Continue}}">
{{- end}}
<title>Connect to inbAI</title>
<style>
body { font-family: system-ui, sans-serif; margin: 0; background: #f6f6f4; color: #1d1d1b; }
main { max-width: 28rem; margin: 3rem auto; padding: 2rem; background: #fff; border: 1px solid #ddd; border-radius: 8px; }
h1 { font-size: 1.4rem; margin-top: 0; }
.message { padding: .75rem; border: 1px solid #c33; border-radius: 4px; background: #fdf0f0; }
label { display: block; font-weight: 600; margin: 1.25rem 0 .4rem; }
input[type=text] { box-sizing: border-box; width: 100%; padding: .6rem; font-size: 1.1rem; font-family: ui-monospace, monospace; letter-spacing: .05em; }
button { margin-top: 1rem; padding: .6rem 1.2rem; font-size: 1rem; }
.note { color: #555; font-size: .9rem; }
</style>
</head>
<body>
<main>
<h1>Connect to inbAI</h1>
{{- if .Message}}
<p class="message" role="alert">{{.Message}}</p>
{{- end}}
{{- if .Form}}
<p>{{if .ClientHost}}An app from <strong>{{.ClientHost}}</strong>{{else}}An app that registered with this server{{end}} asks to connect to the inbAI server at <strong>{{.ServerHost}}</strong>. With the connect code, the connection gets an agent of its own, with no access to any other agent's inboxes. With a reconnect code, it gets back the agent the code was made for.</p>
<p>When you connect, you are sent back to <strong>{{.RedirectHost}}</strong>.</p>
<form method="post" action="{{.Action}}">
{{- range .Fields}}
<input type="hidden" name="{{.Name}}" value="{{.Value}}">
{{- end}}
<label for="code">Connect code or reconnect code</label>
<input id="code" name="code" type="text" autocomplete="off" autocapitalize="characters" spellcheck="false" maxlength="64" required autofocus>
<button type="submit">Connect</button>
</form>
<p class="note">The person who runs this server gives out both codes. Enter one only if you started this connection yourself.</p>
{{- end}}
{{- if .Continue}}
<p>You are being sent back to <strong>{{.RedirectHost}}</strong>.</p>
<p><a href="{{.Continue}}">Continue</a> if nothing happens.</p>
{{- end}}
</main>
</body>
</html>
`))

// writeSignInPage writes the page with the headers that keep it from being framed, cached, or
// sent as a referrer, and lets its form post only here.
func (s *Server) writeSignInPage(w http.ResponseWriter, status int, page signInPage) {
	var buf bytes.Buffer
	if err := signInTemplate.Execute(&buf, page); err != nil {
		logError(w, err)
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString("sign-in page failed\n")
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// signInError shows a page with message and no form. It is the answer whenever the client or
// the redirect URI cannot be trusted, so nothing is sent to the redirect URI.
func (s *Server) signInError(w http.ResponseWriter, status int, message string) {
	s.writeSignInPage(w, status, signInPage{Message: message})
}

// checkedAuthorize is an authorization request whose client and redirect URI passed.
type checkedAuthorize struct {
	req      authorizeRequest
	client   auth.Client
	redirect *url.URL
}

// readAuthorize reads the parameters from values. A parameter given twice is refused.
func readAuthorize(values url.Values) (authorizeRequest, bool) {
	req := authorizeRequest{values: map[string]string{}}
	for _, name := range authorizeParams {
		got := values[name]
		if len(got) > 1 {
			return req, false
		}
		if len(got) == 1 {
			req.values[name] = got[0]
		}
	}
	return req, true
}

// checkAuthorize checks an authorization request. While the client or the redirect URI is in
// doubt it answers with an error page and ok is false. After that, a bad request is sent back
// to the redirect URI with an error, state, and iss, and ok is false too.
func (s *Server) checkAuthorize(w http.ResponseWriter, r *http.Request, values url.Values) (checkedAuthorize, bool) {
	if !s.signIn() {
		s.signInError(w, http.StatusServiceUnavailable, "Sign-in is not available on this server. It needs PostgreSQL, the Stalwart mail backend, and an https public URL.")
		return checkedAuthorize{}, false
	}
	req, ok := readAuthorize(values)
	if !ok {
		s.signInError(w, http.StatusBadRequest, "This sign-in link repeats a parameter. Start again from the app you are connecting.")
		return checkedAuthorize{}, false
	}
	clientID := req.get("client_id")
	if clientID == "" {
		s.signInError(w, http.StatusBadRequest, "This sign-in link names no client. Start again from the app you are connecting.")
		return checkedAuthorize{}, false
	}
	client, err := s.Clients.Lookup(r.Context(), clientID)
	switch {
	case errors.Is(err, auth.ErrBusy):
		s.signInError(w, http.StatusServiceUnavailable, "This server is busy checking apps. Try again in a minute.")
		return checkedAuthorize{}, false
	case errors.Is(err, auth.ErrClient):
		s.signInError(w, http.StatusBadRequest, "This server does not accept the app that sent you here: "+err.Error()+".")
		return checkedAuthorize{}, false
	case err != nil:
		logError(w, err)
		s.signInError(w, http.StatusServiceUnavailable, "The server could not check the app. Try again later.")
		return checkedAuthorize{}, false
	}
	redirectURI := req.get("redirect_uri")
	if err := auth.CheckRedirectURI(redirectURI, s.Clients.RedirectHosts()); err != nil || !auth.RedirectMatches(client.RedirectURIs, redirectURI) {
		s.signInError(w, http.StatusBadRequest, "The address this sign-in would send you back to is not one the app registered.")
		return checkedAuthorize{}, false
	}
	redirect, err := url.Parse(redirectURI)
	if err != nil {
		s.signInError(w, http.StatusBadRequest, "The address this sign-in would send you back to is not valid.")
		return checkedAuthorize{}, false
	}
	if len(req.get("state")) > maxState {
		s.signInError(w, http.StatusBadRequest, "This sign-in link is too long. Start again from the app you are connecting.")
		return checkedAuthorize{}, false
	}
	checked := checkedAuthorize{req: req, client: client, redirect: redirect}
	switch {
	case req.get("response_type") != "code":
		s.redirectError(w, r, checked, "unsupported_response_type", "response_type must be code")
		return checkedAuthorize{}, false
	case req.get("code_challenge_method") != "S256":
		s.redirectError(w, r, checked, "invalid_request", "PKCE is required: send code_challenge with code_challenge_method S256")
		return checkedAuthorize{}, false
	case !auth.ValidPKCE(req.get("code_challenge")):
		s.redirectError(w, r, checked, "invalid_request", "code_challenge must be 43 to 128 characters of A-Z, a-z, 0-9, and -._~")
		return checkedAuthorize{}, false
	case !s.mcpResource(req.get("resource")):
		s.redirectError(w, r, checked, "invalid_target", "resource must be "+s.issuer()+"/mcp")
		return checkedAuthorize{}, false
	}
	return checked, true
}

// mcpResource reports whether an authorization request's resource names this server's MCP
// URL. An absent resource means that URL. One trailing slash is allowed.
func (s *Server) mcpResource(resource string) bool {
	return resource == "" || strings.TrimSuffix(resource, "/") == s.issuer()+"/mcp"
}

// redirectTo sends the person to the checked redirect URI with params, and with state and iss.
// The URI has no fragment, so the parameters are added to its query.
//
// A GET is answered with a redirect. The form's POST is answered with a page that moves on by
// itself and has a link. A browser applies form-action to every redirect that follows a form
// post, and an app's redirect URI often redirects again, to another host or into a desktop
// app. No list of sources can name those hops, so the post must not end in a redirect.
func (s *Server) redirectTo(w http.ResponseWriter, r *http.Request, checked checkedAuthorize, params url.Values) {
	if state := checked.req.get("state"); state != "" {
		params.Set("state", state)
	}
	params.Set("iss", s.issuer())
	target := checked.req.get("redirect_uri")
	if strings.Contains(target, "?") {
		target += "&" + params.Encode()
	} else {
		target += "?" + params.Encode()
	}
	if r.Method == http.MethodPost {
		s.writeSignInPage(w, http.StatusOK, signInPage{RedirectHost: checked.redirect.Host, Continue: target})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) redirectError(w http.ResponseWriter, r *http.Request, checked checkedAuthorize, code, description string) {
	s.redirectTo(w, r, checked, url.Values{"error": {code}, "error_description": {description}})
}

// signInForm shows the form for a checked request. message is shown above it.
func (s *Server) signInForm(w http.ResponseWriter, status int, checked checkedAuthorize, message string) {
	fields := make([]pageField, 0, len(authorizeParams)+1)
	for _, name := range authorizeParams {
		fields = append(fields, pageField{Name: name, Value: checked.req.get(name)})
	}
	fields = append(fields, pageField{Name: "form_token", Value: s.Directory.FormToken(checked.req.fields()...)})
	server := s.issuer()
	if u, err := url.Parse(server); err == nil {
		server = u.Host
	}
	s.writeSignInPage(w, status, signInPage{
		Message:      message,
		Form:         true,
		Action:       s.issuer() + "/oauth/authorize",
		ClientHost:   checked.client.Host,
		ServerHost:   server,
		RedirectHost: checked.redirect.Host,
		Fields:       fields,
	})
}

// authorizePage is GET /oauth/authorize: it checks the request and shows the page.
func (s *Server) authorizePage(w http.ResponseWriter, r *http.Request) {
	checked, ok := s.checkAuthorize(w, r, r.URL.Query())
	if !ok {
		return
	}
	s.signInForm(w, http.StatusOK, checked, "")
}

// authorizeSubmit is POST /oauth/authorize: the page's form. It checks the request again,
// then the form token, then the code. A wrong code shows the page again and counts as a
// failure of the client address. An address with too many failures gets an error page
// before the form is read.
func (s *Server) authorizeSubmit(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	if s.failures.blocked(client) {
		w.Header().Set("Retry-After", retryAfter)
		s.signInError(w, http.StatusTooManyRequests, "Too many failed attempts came from your address. Wait a minute, then start again from the app you are connecting.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, authorizeBodyLimit)
	if err := r.ParseForm(); err != nil {
		s.signInError(w, http.StatusBadRequest, "The form could not be read. Start again from the app you are connecting.")
		return
	}
	checked, ok := s.checkAuthorize(w, r, r.PostForm)
	if !ok {
		return
	}
	if len(r.PostForm["form_token"]) != 1 || !s.Directory.CheckFormToken(r.PostForm.Get("form_token"), checked.req.fields()...) {
		s.signInError(w, http.StatusBadRequest, "This form expired or was changed. Start again from the app you are connecting.")
		return
	}
	host := checked.client.Host
	if host == "" {
		host = checked.redirect.Hostname()
	}
	got, err := s.Service.SignIn(r.Context(), r.PostForm.Get("code"), service.SignInRequest{
		ClientID:    checked.client.ID,
		ClientHost:  host,
		RedirectURI: checked.req.get("redirect_uri"),
		Challenge:   checked.req.get("code_challenge"),
		Resource:    s.issuer() + "/mcp",
	})
	switch {
	case errors.Is(err, service.ErrUnauthorized):
		s.failures.fail(client)
		s.signInForm(w, http.StatusBadRequest, checked, "That code is not right, or this server is not taking new connections. Check the code and try again.")
		return
	case errors.Is(err, service.ErrForbidden):
		s.signInForm(w, http.StatusForbidden, checked, "This server has as many agents as its operator allows. Ask the operator.")
		return
	case errors.Is(err, service.ErrRegistrationUnavailable):
		s.signInError(w, http.StatusServiceUnavailable, "Sign-in is not available on this server.")
		return
	case errors.Is(err, store.ErrClientGone):
		// A full client table removed the client after the page was checked. Nothing was written.
		s.signInError(w, http.StatusBadRequest, "This server no longer knows the app that sent you here. Start again from the app you are connecting.")
		return
	case err != nil:
		logError(w, err)
		s.signInForm(w, http.StatusServiceUnavailable, checked, "The server could not finish the sign-in. Try again.")
		return
	}
	s.redirectTo(w, r, checked, url.Values{"code": {got.Code}})
}
