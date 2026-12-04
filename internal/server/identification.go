package server

import (
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/ravenmk2/antspace/internal/modules/dingapps"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

type identificationPurpose struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func registerIdentification(business *gin.RouterGroup, o Options) {
	const path = "/account/identification-code"
	purposes := []identificationPurpose{{identity.GeneralIdentificationPurpose, "通用身份验证"}}
	if o.DingApps != nil {
		purposes = append(purposes, identificationPurpose{dingapps.StaffBindingPurpose, "钉钉企业绑定"})
	}
	business.GET(path, func(c *gin.Context) {
		current, auth, err := o.Identity.CurrentIdentification(c.Request.Context(), rawSession(c))
		if collaborationFinish(c, o, auth, err) {
			c.Header("Cache-Control", "no-store")
			httpx.Data(c, 200, gin.H{"current": current, "purposes": purposes})
		}
	})
	business.POST(path, func(c *gin.Context) {
		var body struct {
			Purpose string `json:"purpose"`
		}
		if c.Request.ContentLength != 0 && !httpx.Decode(c, &body) {
			return
		}
		if body.Purpose == "" {
			body.Purpose = identity.GeneralIdentificationPurpose
		}
		if !slices.ContainsFunc(purposes, func(p identificationPurpose) bool { return p.Value == body.Purpose }) {
			httpx.Write(c, httpx.Invalid("purpose", "invalid"))
			return
		}
		code, auth, err := o.Identity.RefreshIdentification(c.Request.Context(), rawSession(c), body.Purpose)
		if collaborationFinish(c, o, auth, err) {
			c.Header("Cache-Control", "no-store")
			httpx.Data(c, 200, code)
		}
	})
}
