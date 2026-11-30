package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// CanonicalIDs rewrites each route parameter that holds a UUID to the one
// spelling the database writes. uuid.Parse, which the ownership checks use,
// also reads upper case, 32 hex digits, urn:uuid:… and any character on each
// side of the 36; handlers pass the parameter on as they got it, into
// container names, labels and lock keys (GHSA-p74h-rj9c-xrm5). What is no
// UUID stays as sent, for the handler to refuse.
//
// By name (:id and every :…ID), since a :sha, :key or :token of 32 hex
// digits would parse too.
func CanonicalIDs() gin.HandlerFunc {
	return func(c *gin.Context) {
		for i, p := range c.Params {
			if p.Key != "id" && !strings.HasSuffix(p.Key, "ID") {
				continue
			}
			if u, err := uuid.Parse(p.Value); err == nil {
				c.Params[i].Value = u.String()
			}
		}
		c.Next()
	}
}
