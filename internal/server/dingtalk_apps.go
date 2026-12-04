package server

import (
	"github.com/gin-gonic/gin"
	"github.com/ravenmk2/antspace/internal/modules/dingapps"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

func registerDingApps(api *gin.RouterGroup, o Options) {
	if o.DingApps == nil {
		return
	}
	api.GET("/account/dingtalk-bindings", func(c *gin.Context) {
		list, auth, err := o.DingApps.MyBindings(c.Request.Context(), rawSession(c))
		if collaborationFinish(c, o, auth, err) {
			httpx.Data(c, 200, list)
		}
	})
	api.DELETE("/account/dingtalk-bindings/:id", func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		auth, err := o.DingApps.Unbind(c.Request.Context(), rawSession(c), id)
		if collaborationFinish(c, o, auth, err) {
			c.Status(204)
		}
	})
	handle := func(c *gin.Context) {
		scope := dingapps.Scope{Kind: "platform"}
		var id, gid uint64
		var ok bool
		if c.Param("id") != "" {
			scope.Kind = "project"
			scope.ID, ok = collaborationID(c, "id")
			if !ok {
				return
			}
		}
		if c.Param("appID") != "" {
			id, ok = collaborationID(c, "appID")
			if !ok {
				return
			}
		}
		var w *dingapps.Write
		var d *dingapps.GroupWrite
		if c.Param("groupID") != "" {
			gid, ok = collaborationID(c, "groupID")
			if !ok {
				return
			}
			d = &dingapps.GroupWrite{}
			if !httpx.Decode(c, d) {
				return
			}
		} else if c.Request.Method != "GET" {
			w = &dingapps.Write{}
			if !httpx.Decode(c, w) {
				return
			}
		}
		result, auth, e := o.DingApps.Admin(c.Request.Context(), rawSession(c), scope, id, gid, w, d)
		if collaborationFinish(c, o, auth, e) {
			httpx.Data(c, 200, result)
		}
	}
	for _, base := range []string{"/admin/dingtalk/apps", "/projects/:id/dingtalk/apps"} {
		api.GET(base, handle)
		api.POST(base, handle)
		api.GET(base+"/:appID", handle)
		api.PUT(base+"/:appID", handle)
		api.PUT(base+"/:appID/groups/:groupID", handle)
	}
}
