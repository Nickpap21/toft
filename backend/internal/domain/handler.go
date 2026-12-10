package domain

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Nickpap21/toft/backend/pkg/middleware"
	"github.com/Nickpap21/toft/backend/pkg/respond"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// ServiceOwnershipChecker verifies that a service belongs to the requesting org.
// Satisfied by *service.ServiceManager — defined here to avoid a circular import.
type ServiceOwnershipChecker interface {
	CheckOwnership(ctx context.Context, id, orgID string) (bool, error)
}

// AuditWriter records a change in the workspace's audit log; satisfied by
// org.Service.
type AuditWriter interface {
	WriteAuditLogDetail(ctx context.Context, orgID, actorID, action, resource string, detail map[string]any)
}

// ─── Handler ──────────────────────────────────────────────────────────────────

type Handler struct {
	svc            *Service
	checker        *Checker
	serviceManager ServiceOwnershipChecker
	audit          AuditWriter
	log            *zap.Logger
}

func NewHandler(svc *Service, checker *Checker, sm ServiceOwnershipChecker, log *zap.Logger) *Handler {
	return &Handler{svc: svc, checker: checker, serviceManager: sm, log: log}
}

// WithAudit records domains added and removed in the audit log.
func (h *Handler) WithAudit(a AuditWriter) *Handler {
	h.audit = a
	return h
}

func (h *Handler) RegisterRoutes(r *gin.RouterGroup) {
	r.GET("/domains", h.handleListWorkspace)
	serviceDomains := r.Group("/services/:serviceID/domains")
	{
		serviceDomains.POST("", h.handleCreate)
		serviceDomains.GET("", h.handleList)
		serviceDomains.GET("/check", h.handleCheck)
		serviceDomains.GET("/temporary", h.handleTemporary)
		serviceDomains.PATCH("/:id", h.handleRedirect)
		serviceDomains.DELETE("/:id", h.handleDelete)
	}
}

// handleListWorkspace lists every domain of the active workspace's services
// (the Domains page, D-48). Every member may, viewers included; DNS and
// certificates come from each service's check.
func (h *Handler) handleListWorkspace(c *gin.Context) {
	domains, err := h.svc.ListForOrg(c.Request.Context(), middleware.OrgIDFrom(c))
	if err != nil {
		h.log.Error("failed to list the workspace's domains", zap.Error(err))
		respond.Error(c, http.StatusInternalServerError, "Failed to list domains")
		return
	}
	respond.JSON(c, http.StatusOK, domains)
}

// handleCheck looks up the service's domains' DNS, certificates and
// routing (Checker.Check). Every member may, viewers included.
func (h *Handler) handleCheck(c *gin.Context) {
	orgID := middleware.OrgIDFrom(c)
	serviceID := c.Param("serviceID")
	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, orgID); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}
	check, err := h.checker.Check(c.Request.Context(), serviceID, orgID)
	if err != nil {
		h.log.Error("failed to check domains", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "failed to check the domains")
		return
	}
	respond.JSON(c, http.StatusOK, check)
}

// handleTemporary says what adding a temporary address to the service
// would do now (Service.Temporary). Every member may, viewers included.
func (h *Handler) handleTemporary(c *gin.Context) {
	serviceID := c.Param("serviceID")
	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, middleware.OrgIDFrom(c)); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}
	info, err := h.svc.Temporary(c.Request.Context(), serviceID, c.ClientIP())
	if err != nil {
		h.log.Error("failed to name a temporary address", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "failed to name the temporary address")
		return
	}
	respond.JSON(c, http.StatusOK, info)
}

// refusals are what a create answers when the service can't take the
// domain, each a stable code.
var refusals = []struct {
	err  error
	code string
}{
	{ErrNoPort, "no_port"},
	{ErrPreviewService, "preview_service"},
	{ErrNoHTTPPort, "no_http_port"},
	{ErrNoPublicAddress, "no_public_address"},
	{ErrTemporaryExists, "temporary_exists"},
	{ErrProtectionRequired, "protection_required"},
	{ErrProtectionExists, "protection_exists"},
	{ErrNoCallerAddress, "no_caller_address"},
	{ErrHostnameTaken, "hostname_taken"},
}

// refused answers err when it is one of refusals, and says whether it did.
func refused(c *gin.Context, err error) bool {
	for _, r := range refusals {
		if errors.Is(err, r.err) {
			respond.ErrorData(c, http.StatusConflict, r.err.Error(), gin.H{"code": r.code})
			return true
		}
	}
	return false
}

// createTemporary adds the service's temporary address (AddTemporary). The
// caller's address is the one the server saw (Gin's ClientIP, behind the
// trusted proxies only): nothing in the body or in a header the client
// wrote names it.
func (h *Handler) createTemporary(c *gin.Context, serviceID string, input CreateInput) {
	if input.Hostname != "" || input.RedirectTo != nil {
		respond.ErrorData(c, http.StatusBadRequest, ErrTemporaryTakesNoHostname.Error(), gin.H{"code": "temporary_takes_no_hostname"})
		return
	}
	if !input.TLSEnabled || input.RedirectPermanent != nil {
		respond.ErrorData(c, http.StatusBadRequest, ErrTemporaryTakesNoOptions.Error(), gin.H{"code": "temporary_takes_no_options"})
		return
	}
	created, err := h.svc.AddTemporary(c.Request.Context(), serviceID, middleware.UserIDFrom(c), input.Protection, c.ClientIP())
	if refused(c, err) {
		return
	}
	if err != nil {
		h.log.Error("failed to add a temporary address", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "Failed to create domain")
		return
	}
	if h.audit != nil {
		// The protection changed the service's access control: named as a
		// config save names it, never the password.
		if fields := map[string][]string{ProtectionLogin: {"basic_auth_user", "basic_auth_password"}, ProtectionCallerAddress: {"ip_allowlist"}}[input.Protection]; fields != nil {
			h.audit.WriteAuditLogDetail(c.Request.Context(), middleware.OrgIDFrom(c), middleware.UserIDFrom(c), "service.settings_changed",
				"service:"+serviceID, map[string]any{"fields": fields})
		}
	}
	h.record(c, "service.domain_added", serviceID, created.Hostname)
	respond.JSON(c, http.StatusCreated, created)
}

func (h *Handler) handleCreate(c *gin.Context) {
	if middleware.MemberRoleFrom(c) == "viewer" {
		respond.Error(c, http.StatusForbidden, "forbidden")
		return
	}
	orgID := middleware.OrgIDFrom(c)
	serviceID := c.Param("serviceID")

	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, orgID); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}

	// tls_enabled left out is true: decoding leaves an absent field as it was.
	input := CreateInput{TLSEnabled: true}
	if err := c.ShouldBindJSON(&input); err != nil {
		respond.Error(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if input.Temporary {
		h.createTemporary(c, serviceID, input)
		return
	}
	if input.Protection != "" {
		respond.ErrorData(c, http.StatusBadRequest, ErrProtectionNeedsTemporary.Error(), gin.H{"code": "protection_needs_temporary"})
		return
	}

	domain, err := h.svc.Create(c.Request.Context(), serviceID, middleware.UserIDFrom(c), input)
	if errors.Is(err, ErrInvalidHostname) {
		respond.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if refused(c, err) {
		return
	}
	if refuseRedirect(c, err) {
		return
	}
	if err != nil {
		h.log.Error("failed to create domain", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "Failed to create domain")
		return
	}
	h.record(c, "service.domain_added", serviceID, domain.Hostname)

	respond.JSON(c, http.StatusCreated, domain)
}

// handleRedirect sets where a domain's visitors go: another domain of the
// service, or the app (redirect_to null, required). Developers and up.
func (h *Handler) handleRedirect(c *gin.Context) {
	if middleware.MemberRoleFrom(c) == "viewer" {
		respond.Error(c, http.StatusForbidden, "forbidden")
		return
	}
	orgID := middleware.OrgIDFrom(c)
	serviceID := c.Param("serviceID")
	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, orgID); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}
	var body struct {
		RedirectTo        json.RawMessage `json:"redirect_to"`
		RedirectPermanent *bool           `json:"redirect_permanent"`
	}
	input := RedirectInput{}
	if err := c.ShouldBindJSON(&body); err != nil || len(body.RedirectTo) == 0 || json.Unmarshal(body.RedirectTo, &input.RedirectTo) != nil {
		respond.Error(c, http.StatusBadRequest, "Invalid request body: redirect_to is a domain id, or null to serve the app")
		return
	}
	input.RedirectPermanent = body.RedirectPermanent

	d, target, err := h.svc.SetRedirect(c.Request.Context(), serviceID, c.Param("id"), input)
	if errors.Is(err, ErrNotFound) {
		respond.Error(c, http.StatusNotFound, err.Error())
		return
	}
	if refuseRedirect(c, err) {
		return
	}
	if err != nil {
		h.log.Error("failed to set a domain's redirect", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "Failed to set the redirect")
		return
	}
	if h.audit != nil {
		var to any
		if target != "" {
			to = target
		}
		h.audit.WriteAuditLogDetail(c.Request.Context(), orgID, middleware.UserIDFrom(c), "service.domain_redirect_changed",
			"service:"+serviceID, map[string]any{"hostname": d.Hostname, "redirect_to_hostname": to, "permanent": d.RedirectPermanent})
	}
	respond.JSON(c, http.StatusOK, d)
}

// redirectRefusals are the redirect rules' answers, each a stable code.
var redirectRefusals = []struct {
	err    error
	status int
	code   string
}{
	{ErrRedirectTargetInvalid, http.StatusBadRequest, "redirect_target_invalid"},
	{ErrRedirectWildcard, http.StatusBadRequest, "redirect_wildcard"},
	{ErrRedirectTemporary, http.StatusBadRequest, "redirect_temporary"},
	{ErrRedirectSelf, http.StatusBadRequest, "redirect_loop"},
	{ErrRedirectLoop, http.StatusConflict, "redirect_loop"},
	{ErrRedirectChain, http.StatusConflict, "redirect_chain"},
	{ErrRedirectTarget, http.StatusConflict, "domain_is_redirect_target"},
}

// refuseRedirect answers err when it is a redirect rule's refusal.
func refuseRedirect(c *gin.Context, err error) bool {
	for _, r := range redirectRefusals {
		if errors.Is(err, r.err) {
			respond.ErrorData(c, r.status, r.err.Error(), gin.H{"code": r.code})
			return true
		}
	}
	return false
}

// record writes a domain change to the audit log, against its service.
func (h *Handler) record(c *gin.Context, action, serviceID, hostname string) {
	if h.audit != nil {
		h.audit.WriteAuditLogDetail(c.Request.Context(), middleware.OrgIDFrom(c), middleware.UserIDFrom(c), action,
			"service:"+serviceID, map[string]any{"hostname": hostname})
	}
}

func (h *Handler) handleList(c *gin.Context) {
	orgID := middleware.OrgIDFrom(c)
	serviceID := c.Param("serviceID")

	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, orgID); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}

	domains, err := h.svc.List(c.Request.Context(), serviceID)
	if err != nil {
		h.log.Error("failed to list domains", zap.Error(err), zap.String("service_id", serviceID))
		respond.Error(c, http.StatusInternalServerError, "Failed to list domains")
		return
	}

	respond.JSON(c, http.StatusOK, domains)
}

func (h *Handler) handleDelete(c *gin.Context) {
	if middleware.MemberRoleFrom(c) == "viewer" {
		respond.Error(c, http.StatusForbidden, "forbidden")
		return
	}
	orgID := middleware.OrgIDFrom(c)
	serviceID := c.Param("serviceID")
	id := c.Param("id")

	if owned, err := h.serviceManager.CheckOwnership(c.Request.Context(), serviceID, orgID); err != nil || !owned {
		respond.Error(c, http.StatusNotFound, "service not found")
		return
	}

	hostname, err := h.svc.Delete(c.Request.Context(), serviceID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			respond.Error(c, http.StatusNotFound, err.Error())
			return
		}
		if refuseRedirect(c, err) {
			return
		}
		h.log.Error("failed to delete domain", zap.Error(err), zap.String("domain_id", id))
		respond.Error(c, http.StatusInternalServerError, "Failed to delete domain")
		return
	}
	h.record(c, "service.domain_removed", serviceID, hostname)

	respond.NoContent(c)
}
