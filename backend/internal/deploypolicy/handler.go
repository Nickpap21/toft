package deploypolicy

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Nickpap21/toft/backend/pkg/middleware"
	"github.com/Nickpap21/toft/backend/pkg/respond"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Handler is the thin HTTP adapter for the deploy policy.
type Handler struct {
	svc *Service
	log *zap.Logger
}

// NewHandler creates a deploy policy Handler.
func NewHandler(svc *Service, log *zap.Logger) *Handler {
	return &Handler{svc: svc, log: log}
}

// RegisterRoutes mounts the deploy policy endpoints on a protected group.
// Exception changes and the report are operator-only; the check happens in
// the Service, against the database, on every request.
//
// Granting and revoking an exception ask for the operator's password (D-23's
// re-authentication, D-53, D-56): a session with a recent proof only, never
// an API key. So do a project's compose key grants.
func (h *Handler) RegisterRoutes(rg *gin.RouterGroup) {
	svc := rg.Group("/services/:serviceID/deploy-policy")
	{
		svc.GET("", h.getServicePolicy)
		svc.POST("/exception", h.grantException)
		svc.DELETE("/exception", h.revokeException)
	}
	rg.GET("/deploy-policy/violations", h.report)
	grants := rg.Group("/projects/:projectID/compose-key-grants")
	{
		grants.GET("", h.listKeyGrants)
		grants.POST("", h.grantKey)
		grants.DELETE("/:grantID", h.revokeKeyGrant)
	}
}

func (h *Handler) getServicePolicy(c *gin.Context) {
	p, err := h.svc.ServicePolicy(c.Request.Context(), middleware.UserIDFrom(c), middleware.OrgIDFrom(c), c.Param("serviceID"))
	if err != nil {
		h.writeError(c, err, "failed to read the deploy policy")
		return
	}
	respond.JSONVersioned(c, http.StatusOK, p, p.version)
}

// GrantExceptionInput is the POST /services/:serviceID/deploy-policy/exception body.
type GrantExceptionInput struct {
	AllowedRules []string `json:"allowed_rules" binding:"required"`
	Reason       string   `json:"reason" binding:"required,max=1000"`
	ValuesDigest string   `json:"values_digest" binding:"required"`
	// Version has no binding tag: a missing one is its own refusal,
	// version_required.
	Version string `json:"version"`
}

func (h *Handler) grantException(c *gin.Context) {
	if !h.operatorWithPassword(c) {
		return
	}
	var in GrantExceptionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		respond.Error(c, http.StatusBadRequest, "allowed_rules, reason and values_digest are required")
		return
	}
	e, err := h.svc.GrantException(c.Request.Context(), middleware.UserIDFrom(c), c.Param("serviceID"), in.AllowedRules, in.Reason, in.ValuesDigest, in.Version)
	if err != nil {
		h.writeError(c, err, "failed to grant the exception")
		return
	}
	respond.JSONVersioned(c, http.StatusOK, e, e.version)
}

// RevokeExceptionInput is the optional DELETE body.
type RevokeExceptionInput struct {
	Reason string `json:"reason"`
}

func (h *Handler) revokeException(c *gin.Context) {
	if !h.operatorWithPassword(c) {
		return
	}
	var in RevokeExceptionInput
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&in); err != nil {
			respond.Error(c, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if err := h.svc.RevokeException(c.Request.Context(), middleware.UserIDFrom(c), c.Param("serviceID"), in.Reason); err != nil {
		h.writeError(c, err, "failed to revoke the exception")
		return
	}
	respond.NoContent(c)
}

func (h *Handler) listKeyGrants(c *gin.Context) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 200 {
		respond.ErrorData(c, http.StatusBadRequest, "limit is 1 to 200", gin.H{"code": "bad_limit"})
		return
	}
	at, id, err := respond.ParseCursor(c.Query("cursor"))
	if err == nil && id != "" {
		_, err = uuid.Parse(id)
	}
	if err != nil {
		respond.ErrorData(c, http.StatusBadRequest, "cursor is not one this API issued", gin.H{"code": "bad_cursor"})
		return
	}
	gs, more, err := h.svc.ListComposeKeyGrants(c.Request.Context(), middleware.UserIDFrom(c), middleware.OrgIDFrom(c), c.Param("projectID"), at, id, limit)
	if err != nil {
		h.writeError(c, err, "failed to list the compose key grants")
		return
	}
	next := ""
	if more {
		last := gs[len(gs)-1]
		next = respond.Cursor(last.CreatedAt, last.ID)
	}
	respond.JSONPage(c, http.StatusOK, gs, next)
}

// GrantKeyInput is the POST /projects/:projectID/compose-key-grants body:
// the finding at field of the service, at the value the operator was shown.
type GrantKeyInput struct {
	ServiceID string `json:"service_id" binding:"required"`
	Field     string `json:"field" binding:"required"`
	Value     string `json:"value" binding:"required"`
	Reason    string `json:"reason" binding:"required,max=1000"`
}

func (h *Handler) grantKey(c *gin.Context) {
	if !h.operatorWithPassword(c) {
		return
	}
	var in GrantKeyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		respond.Error(c, http.StatusBadRequest, "service_id, field, value and reason are required")
		return
	}
	g, err := h.svc.GrantComposeKey(c.Request.Context(), middleware.UserIDFrom(c), c.Param("projectID"),
		KeyGrantInput{ServiceID: in.ServiceID, Field: in.Field, Value: in.Value, Reason: in.Reason})
	if err != nil {
		h.writeError(c, err, "failed to grant the compose key")
		return
	}
	respond.JSON(c, http.StatusCreated, g)
}

func (h *Handler) revokeKeyGrant(c *gin.Context) {
	if !h.operatorWithPassword(c) {
		return
	}
	var in RevokeExceptionInput
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&in); err != nil {
			respond.Error(c, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if err := h.svc.RevokeComposeKey(c.Request.Context(), middleware.UserIDFrom(c), c.Param("projectID"), c.Param("grantID"), in.Reason); err != nil {
		h.writeError(c, err, "failed to revoke the compose key grant")
		return
	}
	respond.NoContent(c)
}

func (h *Handler) report(c *gin.Context) {
	r, err := h.svc.Report(c.Request.Context(), middleware.UserIDFrom(c))
	if err != nil {
		h.writeError(c, err, "failed to build the violations report")
		return
	}
	respond.JSON(c, http.StatusOK, r)
}

// operatorWithPassword refuses a non-operator as such, and then asks an
// operator for a recent password confirmation (middleware.RequireReauth).
func (h *Handler) operatorWithPassword(c *gin.Context) bool {
	if err := h.svc.RequireOperator(c.Request.Context(), middleware.UserIDFrom(c)); err != nil {
		h.writeError(c, err, "failed to check the operator")
		return false
	}
	return middleware.RequireReauth(c)
}

func (h *Handler) writeError(c *gin.Context, err error, internalMsg string) {
	if respond.VersionRefused(c, err) {
		return
	}
	switch {
	case errors.Is(err, ErrNotOperator):
		respond.Error(c, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrServiceNotFound):
		respond.Error(c, http.StatusNotFound, "service not found")
	case errors.Is(err, ErrProjectNotFound), errors.Is(err, ErrKeyGrantNotFound):
		respond.ErrorData(c, http.StatusNotFound, err.Error(), gin.H{"code": "not_found"})
	case errors.Is(err, ErrKeyGrantExists):
		respond.ErrorData(c, http.StatusConflict, err.Error(), gin.H{"code": "grant_exists"})
	case errors.Is(err, ErrNotGrantable):
		respond.ErrorData(c, http.StatusConflict, err.Error(), gin.H{"code": "not_grantable"})
	case errors.Is(err, ErrNotFound):
		respond.Error(c, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrInvalidRules), errors.Is(err, ErrReasonRequired):
		respond.Error(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNoWorkspace):
		respond.Error(c, http.StatusConflict, err.Error())
	case errors.Is(err, ErrValuesChanged):
		respond.ErrorData(c, http.StatusConflict, err.Error(), gin.H{"code": "values_changed"})
	default:
		h.log.Error(internalMsg, zap.Error(err))
		respond.Error(c, http.StatusInternalServerError, internalMsg)
	}
}
