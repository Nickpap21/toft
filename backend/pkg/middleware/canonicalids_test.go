package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestCanonicalIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CanonicalIDs())
	r.GET("/s/:serviceID/:id/:sha/:key", func(c *gin.Context) {
		c.String(http.StatusOK, "%s %s %s %s", c.Param("serviceID"), c.Param("id"), c.Param("sha"), c.Param("key"))
	})

	const id = "11111111-2222-3333-4444-aaaaaaaaaaaa"
	hex := strings.ReplaceAll(id, "-", "")
	get := func(path string) string {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Body.String()
	}

	// Every spelling uuid.Parse reads reaches the handler as the one the
	// database writes.
	for _, typed := range []string{id, strings.ToUpper(id), hex, "urn:uuid:" + id, ";" + id + ";", "%3E" + id + "%3E", "{" + id + "}"} {
		assert.Equal(t, id+" "+id+" x y", get("/s/"+typed+"/"+typed+"/x/y"), typed)
	}
	// What is no UUID stays as sent, for the handler to refuse.
	assert.Equal(t, "nope 12 x y", get("/s/nope/12/x/y"))
	// Only the parameters that hold IDs: a commit or a variable of 32 hex
	// digits is no UUID.
	assert.Equal(t, id+" "+id+" "+hex+" "+hex, get("/s/"+id+"/"+id+"/"+hex+"/"+hex))
}
