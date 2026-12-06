package server

import (
	"github.com/gin-gonic/gin"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	i "github.com/ravenmk2/antspace/internal/modules/integrations"
)

func registerRepositoryLabels(api *gin.RouterGroup, s *i.Service, finish func(*gin.Context, i.Result, *identity.Auth, error, int)) {
	for _, base := range []string{"/projects/:id/labels", "/projects/:id/repository-labels"} {
		legacy := base == "/projects/:id/repository-labels"
		api.GET(base, func(c *gin.Context) {
			pid, ok := parseID(c)
			if !ok {
				return
			}
			kind := c.Query("object_type")
			if legacy {
				kind = i.RepositoryObjectType
			}
			r, a, e := s.ProjectLabels(c.Request.Context(), rawSession(c), pid, kind)
			finish(c, r, a, e, 200)
		})
		for _, method := range []string{"POST", "PATCH", "DELETE"} {
			path := base
			if method != "POST" {
				path += "/:lid"
			}
			api.Handle(method, path, func(c *gin.Context) {
				pid, ok := parseID(c)
				if !ok {
					return
				}
				var id uint64
				if method != "POST" {
					id, ok = collaborationID(c, "lid")
					if !ok {
						return
					}
				}
				var w i.ProjectLabelWrite
				if method != "DELETE" && !collaborationBody(c, &w) {
					return
				}
				r, a, e := s.WriteProjectLabel(c.Request.Context(), rawSession(c), pid, id, w, method == "DELETE", legacy, c.GetHeader("If-Match"), metadata(c))
				status := 200
				if method == "POST" {
					status = 201
				}
				finish(c, r, a, e, status)
			})
		}
	}
	api.PUT("/projects/:id/repositories/:rid/labels", func(c *gin.Context) {
		pid, ok := parseID(c)
		if !ok {
			return
		}
		rid, ok := collaborationID(c, "rid")
		if !ok {
			return
		}
		var w i.RepositoryLabelsWrite
		if !collaborationBody(c, &w) {
			return
		}
		r, a, e := s.SetRepositoryLabels(c.Request.Context(), rawSession(c), pid, rid, w, c.GetHeader("If-Match"), metadata(c))
		finish(c, r, a, e, 200)
	})
}
