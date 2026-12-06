package api

import (
	"net/http"

	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
)

// handleWellKnownClient implements GET /.well-known/matrix/client.
func (a *App) handleWellKnownClient(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.HomeServerConfiguration())
}

// handleWellKnownServer implements GET /.well-known/matrix/server.
func (a *App) handleWellKnownServer(w http.ResponseWriter, r *http.Request) {
	// This document is an instruction to strangers about where this server can be
	// reached, and a stranger that cannot reach it has no way to prove a word it was
	// sent. So it always names a port.
	//
	// A port-less value is not a free shorthand: implementations read it differently.
	// Synapse reads "matrix.example" as port 443; a reader taking the registered
	// federation port knocks on 8448 instead. Measured on 2026-12-06 when
	// matrix.enimatek.nl moved to Lattice with a bare name here: peers dialed :8448,
	// were refused, could not fetch the signing key through that port either, and every
	// federation request came back as a key error - "signed with ed25519:3F8d50EQ,
	// which it does not publish" - which looks exactly like a broken takeover and is
	// instead one missing string. Naming the port ends the argument.
	advertised := a.cfg.FederationAdvertise
	if advertised == "" {
		advertised = a.cfg.ServerName
	}
	advertised = federation.AdvertiseAuthority(advertised)
	writeJSON(w, http.StatusOK, matrix.Object{"m.server": advertised})
}

// handleWellKnownSupport implements GET /.well-known/matrix/support.
func (a *App) handleWellKnownSupport(w http.ResponseWriter, r *http.Request) {
	body := matrix.Object{}
	if a.cfg.SupportEmail != "" {
		body["matrix_id"] = a.cfg.AdminMatrixID
		body["email_address"] = a.cfg.SupportEmail
	} else {
		body["m.homeserver"] = matrix.Object{}
	}
	writeJSON(w, http.StatusOK, body)
}

// handleVersions implements GET /_matrix/client/versions.
func (a *App) handleVersions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.Versions())
}

// handleCapabilities implements GET /_matrix/client/v1/capabilities.
func (a *App) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.Capabilities())
}

// handleAuthMetadata implements GET /_matrix/client/v1/auth_metadata. Lattice
// authenticates with passwords and access tokens rather than OAuth 2.0.
func (a *App) handleAuthMetadata(w http.ResponseWriter, r *http.Request) {
	a.writeError(w, r, matrix.ErrNotFound("this homeserver does not use OAuth 2.0 for authentication"))
}
