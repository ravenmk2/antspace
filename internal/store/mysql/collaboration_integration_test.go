package mysql

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/media"
)

func verifyCollaborationHTTP(t *testing.T, backend *Store, dataDir string, admin, member, outsider *apiClient, adminID, memberID string) {
	create := func(kind, code, name string, ids []string) map[string]any {
		return testData(admin.call(t, "POST", "/"+kind, map[string]any{"code": code, "name": name, "admin_user_ids": ids}, 201, nil))
	}
	project := create("projects", "QA_Project", "协作测试项目", []string{adminID})
	team := create("teams", "QA_Team", "协作测试团队", []string{memberID})
	p, g := "/projects/"+project["id"].(string), "/teams/"+team["id"].(string)
	get := func(path string) map[string]any { return testData(admin.call(t, "GET", path, nil, 200, nil)) }
	head := func(path, field string) map[string]string {
		return map[string]string{"If-Match": get(path)[field].(string)}
	}
	t.Run("TeamMemberAvatar", func(t *testing.T) {
		members := get(g + "/members")["items"].([]any)
		if _, ok := members[0].(map[string]any)["avatar_file_id"]; ok {
			t.Fatal("member without an avatar should omit the avatar ID")
		}
		draft := testData(upload(t, admin, avatarPNG(t), 201))
		avatarID := draft["id"].(string)
		_, userTag := admin.user(t, memberID)
		admin.call(t, "PATCH", "/admin/users/"+memberID, map[string]any{"avatar_upload_id": avatarID}, 200, map[string]string{"If-Match": userTag})
		members = testData(member.call(t, "GET", g+"/members", nil, 200, nil))["items"].([]any)
		if members[0].(map[string]any)["avatar_file_id"] != avatarID {
			t.Fatal("team member response did not project the attached avatar")
		}
		for _, path := range []string{"/admin/collaboration/user-options", p + "/member-options"} {
			items := admin.call(t, "GET", path+"?q="+url.QueryEscape("中文用户"), nil, 200, nil)["data"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["avatar_file_id"] != avatarID {
				t.Fatal("user option did not project the attached avatar")
			}
		}
		imageResponse(t, member, avatarID, 200, nil)
		outsider.call(t, "GET", g+"/members", nil, 404, nil)
		_, userTag = admin.user(t, memberID)
		admin.call(t, "PATCH", "/admin/users/"+memberID, map[string]any{"avatar_upload_id": nil}, 200, map[string]string{"If-Match": userTag})
	})
	t.Run("CompleteUserOptions", func(t *testing.T) {
		const prefix = "picker_coverage_"
		t.Cleanup(func() {
			if _, err := backend.db.Exec("DELETE FROM `user` WHERE username LIKE 'picker!_coverage!_%' ESCAPE '!' "); err != nil {
				t.Error(err)
			}
		})
		for i := range 105 {
			if _, err := backend.db.Exec("INSERT INTO `user` (username,display_name,created_at,updated_at) VALUES (?,?,UTC_TIMESTAMP(3),UTC_TIMESTAMP(3))", fmt.Sprintf("%s%03d", prefix, i), fmt.Sprintf("选择器用户 %03d", i)); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{"/admin/collaboration/user-options", p + "/member-options", g + "/member-options"} {
			items := admin.call(t, "GET", path+"?q="+prefix, nil, 200, nil)["data"].([]any)
			if len(items) != 105 || items[104].(map[string]any)["username"] != prefix+"104" {
				t.Fatalf("%s truncated or reordered candidates: %d", path, len(items))
			}
			if _, ok := items[0].(map[string]any)["avatar_file_id"]; ok {
				t.Fatal("option without avatar must omit avatar ID")
			}
		}
	})
	t.Run("UnicodeSearch", func(t *testing.T) {
		for _, tc := range []struct {
			kind, query string
			want        float64
		}{
			{"projects", "协作测试项目", 1},
			{"teams", "协作测试团队", 1},
			{"projects", "qa_project", 1},
			{"teams", "不存在的团队🧪", 0},
			{"projects", "%", 0},
			{"teams", "!", 0},
		} {
			result := testData(admin.call(t, "GET", "/"+tc.kind+"?scope=all&status=all&page_size=1&q="+url.QueryEscape(tc.query), nil, 200, nil))
			if result["total"] != tc.want || len(result["items"].([]any)) != int(tc.want) {
				t.Fatalf("%s search %q: unexpected count or items", tc.kind, tc.query)
			}
		}
		for _, path := range []string{"/admin/collaboration/user-options", p + "/member-options"} {
			result := admin.call(t, "GET", path+"?q="+url.QueryEscape("中文用户"), nil, 200, nil)
			items := result["data"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["id"] != memberID {
				t.Fatal("Chinese display-name search did not return the member")
			}
		}
		items := admin.call(t, "GET", p+"/team-options?q="+url.QueryEscape("协作测试团队"), nil, 200, nil)["data"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != team["id"] {
			t.Fatal("Chinese team-option search did not return the team")
		}
	})
	icon := testData(uploadAt(t, admin, "/icon-uploads", avatarPNG(t), 201))
	iconID := icon["id"].(string)
	outsider.call(t, "GET", "/icons/"+iconID, nil, 404, nil)
	admin.call(t, "PATCH", p, map[string]any{"icon": map[string]any{"type": "upload", "file_id": iconID}}, 200, head(p, "etag"))
	if response := admin.send(t, "GET", "/icons/"+iconID, nil, nil); response.Code != 200 || response.Header().Get("Content-Type") != "image/png" {
		t.Fatal("bound icon unreadable")
	}
	admin.call(t, "PATCH", g, map[string]any{"icon": map[string]any{"type": "upload", "file_id": iconID}}, 409, head(g, "etag"))
	admin.call(t, "DELETE", "/icon-uploads/"+iconID, nil, 409, nil)
	outsider.call(t, "GET", "/icons/"+iconID, nil, 404, map[string]string{"If-None-Match": "*"})
	admin.call(t, "PATCH", p, map[string]any{"icon": map[string]any{"type": "builtin", "key": "code"}}, 200, head(p, "etag"))
	admin.call(t, "GET", "/icons/"+iconID, nil, 404, nil)
	if _, e := backend.db.Exec("UPDATE icon_file SET orphaned_at=? WHERE id=?", time.Now().UTC().Add(-25*time.Hour), iconID); e != nil {
		t.Fatal(e)
	}
	if e := collaboration.CleanIcons(context.Background(), backend, media.NewIcons(dataDir), time.Now().UTC()); e != nil {
		t.Fatal(e)
	}
	var remaining int
	if e := backend.db.Get(&remaining, "SELECT COUNT(*) FROM icon_file WHERE id=?", iconID); e != nil || remaining != 0 {
		t.Fatal("orphan icon was not pruned", e)
	}
	member.call(t, "POST", "/projects", map[string]any{"code": "Denied", "name": "拒绝创建", "admin_user_ids": []string{memberID}}, 403, nil)
	member.call(t, "GET", "/projects?scope=all", nil, 403, nil)
	outsider.call(t, "GET", p, nil, 404, nil)
	expectCode(t, admin.call(t, "POST", "/projects", map[string]any{"code": "qa_project", "name": "另一个名称", "admin_user_ids": []string{adminID}}, 409, nil), "CODE_CONFLICT")
	expectCode(t, admin.call(t, "POST", "/projects", map[string]any{"code": "Unique_Name", "name": "协作测试项目", "admin_user_ids": []string{adminID}}, 409, nil), "NAME_CONFLICT")
	admin.call(t, "PATCH", p, map[string]any{"summary": "首次更新"}, 200, head(p, "etag"))
	admin.call(t, "PATCH", p, map[string]any{"summary": "过期更新"}, 412, map[string]string{"If-Match": project["etag"].(string)})
	admin.call(t, "POST", p+"/teams", map[string]any{"team_id": team["id"]}, 204, head(p, "membership_etag"))
	if testData(member.call(t, "GET", p, nil, 200, nil))["direct_role"] != "" {
		t.Fatal("team grant became direct membership")
	}
	member.call(t, "PATCH", p, map[string]any{"name": "越权"}, 403, head(p, "etag"))
	roles := p + "/roles"
	roleWrite := map[string]any{"name": "Release operator", "description": "发布操作员"}
	role := testData(admin.call(t, "POST", roles, roleWrite, 201, nil))
	rolePath := roles + "/" + role["id"].(string)
	assignment := map[string]any{"user_ids": []string{memberID}}
	setRoleMembers := func(t *testing.T) {
		t.Helper()
		admin.call(t, "PUT", rolePath+"/members", assignment, 204, head(rolePath, "etag"))
	}
	if !t.Run("ProjectRolePermissionsAndVersions", func(t *testing.T) {
		outsider.call(t, "GET", roles, nil, 404, nil)
		member.call(t, "GET", roles, nil, 200, nil)
		member.call(t, "POST", roles, roleWrite, 403, nil)
		member.call(t, "PUT", rolePath+"/members", assignment, 403, head(rolePath, "etag"))
		expectCode(t, admin.call(t, "POST", roles, map[string]any{"name": "release operator"}, 409, nil), "NAME_CONFLICT")
		other := create("projects", "QA_Other_Role", "另一个角色范围", []string{adminID})
		otherRoles := "/projects/" + other["id"].(string) + "/roles"
		admin.call(t, "POST", otherRoles, roleWrite, 201, nil)
		admin.call(t, "GET", otherRoles+"/"+role["id"].(string), nil, 404, nil)
		options := admin.call(t, "GET", p+"/role-member-options?q=member", nil, 200, nil)["data"].([]any)
		if len(options) != 1 || options[0].(map[string]any)["id"] != memberID {
			t.Fatal("inherited member missing from role candidates")
		}
		invalid := map[string]any{"user_ids": []string{memberID, "9999999"}}
		admin.call(t, "PUT", rolePath+"/members", invalid, 422, head(rolePath, "etag"))
		if get(rolePath)["member_count"] != float64(0) {
			t.Fatal("invalid role update was partially applied")
		}
		setRoleMembers(t)
		firstTag := map[string]string{"If-Match": role["etag"].(string)}
		admin.call(t, "PUT", rolePath+"/members", assignment, 412, firstTag)
		updated := testData(admin.call(t, "PATCH", rolePath, map[string]any{"name": "发布操作员"}, 200, head(rolePath, "etag")))
		if updated["id"] != role["id"] || updated["member_count"] != float64(1) {
			t.Fatalf("renaming lost the role or its bindings: %v", updated)
		}
	}) {
		return
	}
	admin.call(t, "POST", p+"/members", map[string]any{"user_id": memberID, "role": "member"}, 204, head(p, "membership_etag"))
	page := testData(member.call(t, "GET", p+"/members?page_size=1", nil, 200, nil))
	if page["total"] != float64(2) || len(page["items"].([]any)) != 1 || page["membership_etag"] == "" {
		t.Fatal("effective member pagination missing")
	}
	filtered := testData(member.call(t, "GET", p+"/members?q=member", nil, 200, nil))
	if filtered["total"] != float64(1) || len(filtered["items"].([]any)[0].(map[string]any)["sources"].([]any)) != 2 {
		t.Fatal("member sources were not merged before filtering")
	}
	memberRoles := filtered["items"].([]any)[0].(map[string]any)["custom_roles"].([]any)
	if len(memberRoles) != 1 || memberRoles[0].(map[string]any)["name"] != "发布操作员" {
		t.Fatal("custom role was not projected on the member list")
	}
	sidebar := testData(member.call(t, "GET", "/me/sidebar-shortcuts", nil, 200, nil))
	member.call(t, "PUT", "/me/sidebar-shortcuts/projects", map[string]any{"ids": []string{project["id"].(string)}}, 200, map[string]string{"If-Match": sidebar["projects"].(map[string]any)["etag"].(string)})
	member.call(t, "POST", p+"/leave", nil, 204, nil)
	member.call(t, "GET", p, nil, 200, nil)
	if get(rolePath)["member_count"] != float64(1) {
		t.Fatal("role removed despite remaining team source")
	}
	sidebar = testData(member.call(t, "GET", "/me/sidebar-shortcuts", nil, 200, nil))
	if len(sidebar["projects"].(map[string]any)["items"].([]any)) != 1 {
		t.Fatal("pin removed despite remaining team source")
	}
	member.call(t, "POST", g+"/leave", nil, 204, nil)
	if get(rolePath)["member_count"] != float64(0) {
		t.Fatal("role retained after last source removed")
	}
	member.call(t, "GET", p, nil, 404, nil)
	member.call(t, "GET", g, nil, 404, nil)
	sidebar = testData(member.call(t, "GET", "/me/sidebar-shortcuts", nil, 200, nil))
	if len(sidebar["projects"].(map[string]any)["items"].([]any)) != 0 {
		t.Fatal("pin retained after last source removed")
	}
	admin.call(t, "POST", g+"/members", map[string]any{"user_id": memberID, "role": "admin"}, 204, head(g, "membership_etag"))
	member.call(t, "GET", p, nil, 200, nil)
	if get(rolePath)["member_count"] != float64(0) {
		t.Fatal("role silently restored after member rejoined")
	}
	setRoleMembers(t)
	admin.call(t, "DELETE", p+"/teams/"+team["id"].(string), nil, 204, head(p, "membership_etag"))
	if get(rolePath)["member_count"] != float64(0) {
		t.Fatal("role retained after team was unlinked")
	}
	admin.call(t, "POST", p+"/teams", map[string]any{"team_id": team["id"]}, 204, head(p, "membership_etag"))
	setRoleMembers(t)
	admin.call(t, "POST", p+"/archive", nil, 204, head(p, "etag"))
	member.call(t, "GET", p, nil, 200, nil)
	admin.call(t, "PATCH", p, map[string]any{"summary": "只读"}, 409, head(p, "etag"))
	admin.call(t, "DELETE", rolePath, nil, 409, head(rolePath, "etag"))
	if get(rolePath)["member_count"] != float64(1) {
		t.Fatal("role bindings changed when project was archived")
	}
	admin.call(t, "POST", p+"/restore", nil, 204, head(p, "etag"))
	admin.call(t, "POST", g+"/dissolve", nil, 204, head(g, "dissolve_etag"))
	member.call(t, "GET", p, nil, 404, nil)
	if get(p)["member_count"] != float64(1) {
		t.Fatal("dissolved team still contributes members")
	}
	if get(rolePath)["member_count"] != float64(0) {
		t.Fatal("role retained after team was dissolved")
	}
	admin.call(t, "DELETE", rolePath, nil, 204, head(rolePath, "etag"))
	admin.call(t, "GET", rolePath, nil, 404, nil)
}
