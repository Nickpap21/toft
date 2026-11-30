package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// Every route of the router gets its IDs in one spelling
// (middleware.CanonicalIDs, GHSA-p74h-rj9c-xrm5): handlers pass a route's ID
// on as they got it, into container names, labels and lock keys.
func TestRouterHandsHandlersCanonicalIDs(t *testing.T) {
	r := testRouter()
	r.GET("/probe/:serviceID", func(c *gin.Context) { c.String(http.StatusOK, "%s", c.Param("serviceID")) })

	const id = "11111111-2222-3333-4444-aaaaaaaaaaaa"
	for _, typed := range []string{";" + id + ";", "urn:uuid:" + id, "11111111222233334444aaaaaaaaaaaa", "11111111-2222-3333-4444-AAAAAAAAAAAA"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe/"+typed, nil))
		assert.Equal(t, id, w.Body.String(), typed)
	}
}
