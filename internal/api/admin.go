package api

import (
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
	"net/http"
	"strconv"
)

// adminFlags maps the administrative account flags to their JSON field names.
var adminFlags = map[string]string{
	"lock":    "locked",
	"suspend": "suspended",
}

// handleAdminFlagGet implements GET /_matrix/client/v1/admin/{flag}/{userId}.
//
//	@Summary	Read an account flag (admin only)
//	@Tags		admin
//	@Produce	json
//	@Param		flag	path	string	true	"lock or suspend"
//	@Success	200		{object}	map[string]bool
//	@Router		/_matrix/client/v1/admin/{flag}/{userId} [get]
func (a *App) handleAdminFlagGet(w http.ResponseWriter, r *http.Request) {
	flag, ok := adminFlagOr404(a, w, r)
	if !ok {
		return
	}
	value, err := a.svc.AccountFlags(r.Context(), r.PathValue("userId"), flag)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{adminFlags[flag]: value})
}

// handleAdminFlagSet implements PUT /_matrix/client/v1/admin/{flag}/{userId}.
//
//	@Summary	Set an account flag (admin only)
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Param		flag	path	string	true	"lock or suspend"
//	@Success	200		{object}	map[string]bool
//	@Router		/_matrix/client/v1/admin/{flag}/{userId} [put]
func (a *App) handleAdminFlagSet(w http.ResponseWriter, r *http.Request) {
	flag, ok := adminFlagOr404(a, w, r)
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	value, err := a.svc.SetAccountFlag(r.Context(), r.PathValue("userId"), flag, enabled, true, nil)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{adminFlags[flag]: value})
}

// adminFlagOr404 resolves the flag path segment.
func adminFlagOr404(a *App, w http.ResponseWriter, r *http.Request) (string, bool) {
	flag := r.PathValue("flag")
	if _, ok := adminFlags[flag]; !ok {
		a.writeError(w, r, matrix.ErrNotFound("unknown account flag %q", flag))
		return "", false
	}
	return flag, true
}

// handleAdminMaintenance implements POST /_synapse/admin/v1/maintenance. It runs
// the housekeeping pass that drops expired to-device messages, remembered
// transaction ids and typing indicators nobody refreshed.
//
//	@Summary	Run server housekeeping
//	@Tags		administration
//	@Produce	json
//	@Success	200	{object}	service.MaintenanceReport
//	@Router		/_synapse/admin/v1/maintenance [post]
func (a *App) handleAdminMaintenance(w http.ResponseWriter, r *http.Request) {
	report, err := a.svc.RunMaintenance(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// handleAdminReports implements GET /_matrix/client/v1/admin/reports: the abuse
// reports clients have filed, newest first.
//
//	@Summary	List abuse reports
//	@Tags		administration
//	@Produce	json
//	@Param		kind	query	string	false	"event, room or user"
//	@Param		room_id	query	string	false	"only reports about this room"
//	@Param		user_id	query	string	false	"only reports about this user"
//	@Param		reporter	query	string	false	"only reports filed by this user"
//	@Success	200	{object}	object
//	@Router		/_matrix/client/v1/admin/reports [get]
func (a *App) handleAdminReports(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 100)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	offset, err := queryInt(r, "offset", 0)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	query := service.ReportQuery{
		Kind:     queryValue(r, "kind", ""),
		RoomID:   queryValue(r, "room_id", ""),
		EventID:  queryValue(r, "event_id", ""),
		UserID:   queryValue(r, "user_id", ""),
		Reporter: queryValue(r, "reporter", ""),
		Limit:    limit,
		Offset:   offset,
	}
	reports, total, err := a.svc.Reports(r.Context(), query)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{"reports": reports, "total": total})
}

// handleFederationQueue implements GET /_lattice/federation/queue.
//
// The answer is the queue's own view: one entry per server with what is waiting for it, the
// transaction in flight if there is one, how often that transaction has been tried, when it will
// be asked again, and the peer's last words. `server` narrows it to one destination.
//
//	@Summary	What the federation queue holds, per server
//	@Description	Oldest work first. A next_try far in the future is the answer to "why is
//	@Description	nothing leaving for this server".
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		server	query	string	false	"server name to look at alone"
//	@Param		limit	query	int		false	"destinations to report, 50 by default"
//	@Success	200		"the queue"
//	@Router		/_lattice/federation/queue [get]
func (a *App) handleFederationQueue(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := queryValue(r, "limit", ""); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 1000 {
			a.writeError(w, r, matrix.ErrInvalidParam("limit has to be between 1 and 1000"))
			return
		}
		limit = n
	}
	rows, err := a.svc.FederationQueue(r.Context(), queryValue(r, "server", ""), limit)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{"destinations": rows})
}

// handleLegacy implements GET /_lattice/legacy.
//
// The ledger of everything this server accepts that the specification does not write, with the
// reason it was added and what would have to change upstream before it can go. `uses` is counted
// since this process started, so a row that reads zero after a week of calls is a row that can be
// deleted; -1 means nothing counts it and the row says where else to look.
//
//	@Summary	Which legacy and unstable surface this server still reads
//	@Description	One row per compatibility reading: what it accepts, why it was added, where it
//	@Description	lives, and the condition for deleting it.
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	"the ledger"
//	@Router		/_lattice/legacy [get]
//
// handleMediaStatus implements GET /_lattice/media: where this server keeps content, how much of it
// lives in each place, and the two numbers that say whether its files and its rows still agree.
//
// A content directory is the first place a server loses content quietly: a row that promises a file
// which is no longer there answers "not found" to a client and looks like a broken link, not like
// damage. This endpoint is where that number is visible before a room full of grey circles is.
//
//	@Summary	Where content lives and whether it is all still here
//	@Description	Storage totals per place the bytes live, the count of downloads that met a missing
//	@Description	file, and what the start-time sweep of the content directory removed.
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	"the content store's status"
//	@Router		/_lattice/media [get]
func (a *App) handleMediaStatus(w http.ResponseWriter, r *http.Request) {
	status, err := a.svc.MediaStatus()
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (a *App) handleLegacy(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, matrix.Object{
		"doc":  "docs/LEGACY.md",
		"rows": service.LegacyAudit(),
	})
}
