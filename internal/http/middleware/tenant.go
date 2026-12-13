package middleware

import (
	"net/http"
	"strings"

	"github.com/Ulpio/vergo/internal/domain/org"
	"github.com/Ulpio/vergo/internal/domain/userctx"
	"github.com/gin-gonic/gin"
)

const ctxOrgID = "org_id"

// Tenant resolves the organization of the request and the caller's role in it.
//
// An API key is bound to one organization: X-Org-ID may repeat it but not
// change it. The key acts for the user who created it, with member rights at
// most, and stops working when that user leaves the organization.
func Tenant(orgSvc org.Service, ctxSvc userctx.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := UserID(c)
		if !ok || uid == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing_user"})
			return
		}
		// 1) tenta header
		orgID := strings.TrimSpace(c.GetHeader("X-Org-ID"))
		viaKey := c.GetBool(ctxAPIKeyAuth)
		if viaKey {
			keyOrg, _ := OrgID(c)
			if orgID != "" && orgID != keyOrg {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "org_mismatch"})
				return
			}
			orgID = keyOrg
		}
		// 2) fallback para contexto persistido
		if orgID == "" && ctxSvc != nil {
			if id, ok2, _ := ctxSvc.GetActiveOrg(uid); ok2 {
				orgID = id
			}
		}
		if orgID == "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "missing_org_id"})
			return
		}
		okM, role, err := orgSvc.IsMember(orgID, uid)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "tenant_check_failed"})
			return
		}
		if !okM {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "not_a_member"})
			return
		}
		if viaKey {
			role = "member"
		}
		c.Set(ctxOrgID, orgID)
		if role != "" {
			c.Set(ctxRole, role)
		}
		c.Next()
	}
}

// MatchOrgParam rejects requests whose organization in the path is not the one
// the caller was authorized for. Roles are checked against the tenant, so
// without this an owner of one organization could act on any other.
func MatchOrgParam(param string) gin.HandlerFunc {
	return func(c *gin.Context) {
		orgID, ok := OrgID(c)
		if !ok || c.Param(param) != orgID {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "org_mismatch"})
			return
		}
		c.Next()
	}
}

func OrgID(c *gin.Context) (string, bool) {
	v, ok := c.Get(ctxOrgID)
	if !ok {
		return "", false
	}
	id, _ := v.(string)
	return id, id != ""
}
