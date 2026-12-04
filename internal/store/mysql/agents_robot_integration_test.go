package mysql

import (
	"fmt"
	"strings"
	"testing"

	a "github.com/ravenmk2/antspace/internal/modules/agents"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/cryptox"
)

func init() {
	agentIntegrationCases = append(agentIntegrationCases, struct {
		Name string
		Run  func(*testing.T, *agentIntegrationFixture)
	}{"robot_identity", agentRobotIdentity})
}

func agentRobotIdentity(t *testing.T, f *agentIntegrationFixture) {
	ctx, raw, svc := f.Context, f.AdminToken, f.Agents
	key := cryptox.ID()
	request := a.DefinitionCreate{Code: cryptox.ID(), Name: "  " + strings.Repeat("机", 100) + "  ", Mode: "service", ScopeKind: "platform"}
	countRobots := func() int {
		t.Helper()
		var n int
		if err := f.Store.db.GetContext(ctx, &n, "SELECT COUNT(*) FROM user WHERE account_type='robot'"); err != nil {
			t.Fatal(err)
		}
		return n
	}
	initial := countRobots()
	created, err := svc.CreateDefinition(ctx, raw, key, request)
	if err != nil {
		t.Fatal(err)
	}
	agent := created.Data.(*a.Definition)
	if agent.RobotUserID == nil || agent.CloudComputerMode != "user_dedicated" || agent.PoolCapacity != nil {
		t.Fatal("service agent did not atomically create a dedicated robot and unlimited user-dedicated mode")
	}
	robot, actor, err := f.Identity.User(ctx, raw, *agent.RobotUserID)
	if err != nil {
		t.Fatal(err)
	}
	if robot.AccountType != "robot" || robot.Status != "active" || robot.DisplayName != strings.TrimSpace(request.Name) || robot.ManagedAgentID == nil || *robot.ManagedAgentID != agent.ID {
		t.Fatalf("invalid bound robot: %+v", robot)
	}
	replay, err := svc.CreateDefinition(ctx, raw, key, request)
	if err != nil || !replay.Replayed || replay.Location != created.Location || countRobots() != initial+1 {
		t.Fatal("creation replay duplicated the robot", err)
	}
	failed := request
	failed.Code = cryptox.ID()
	failed.SandboxSpecID = new(uint64(999999))
	if _, err = svc.CreateDefinition(ctx, raw, cryptox.ID(), failed); err == nil || countRobots() != initial+1 {
		t.Fatal("failed pool setup retained a robot", err)
	}
	chat := request
	chat.Mode, chat.ExecutorKind, chat.Code = "chat", "chat_user", cryptox.ID()
	human, err := svc.CreateDefinition(ctx, raw, cryptox.ID(), chat)
	if err != nil || human.Data.(*a.Definition).RobotUserID != nil || countRobots() != initial+1 {
		t.Fatal("human execution created a robot", err)
	}
	chat.ExecutorKind, chat.Code = "robot", cryptox.ID()
	other, err := svc.CreateDefinition(ctx, raw, cryptox.ID(), chat)
	if err != nil {
		t.Fatal(err)
	}
	otherID := other.Data.(*a.Definition).RobotUserID
	if otherID == nil || *otherID == robot.ID || countRobots() != initial+2 {
		t.Fatal("same-name assistants must own distinct robot accounts")
	}
	chat.CloudComputerMode = "shared_pool"
	chat.Code, chat.RobotUserID, chat.PoolCapacity = cryptox.ID(), &robot.ID, new(3)
	shared, err := svc.CreateDefinition(ctx, raw, cryptox.ID(), chat)
	if err != nil {
		t.Fatal(err)
	}
	peer := shared.Data.(*a.Definition)
	if *peer.RobotUserID != robot.ID || *peer.PoolCapacity != 3 || countRobots() != initial+2 {
		t.Fatal("existing robot was not reused with a separate pool")
	}
	account, _, err := f.Identity.User(ctx, raw, robot.ID)
	if err != nil || account.BoundAgentCount != 2 || account.ManagedAgentID != nil {
		t.Fatal("invalid shared robot projection", err)
	}
	filtered, err := svc.ListDefinitions(ctx, raw, a.Query{RobotUserID: robot.ID, Page: 1, PageSize: 10})
	if err != nil || filtered.Pagination.Total != 2 {
		t.Fatal("invalid robot filter", err)
	}
	chat.Code, chat.RobotUserID = cryptox.ID(), &actor.User.ID
	if _, err = svc.CreateDefinition(ctx, raw, cryptox.ID(), chat); err == nil {
		t.Fatal("human accepted as robot")
	}
	var passwords int
	if err = f.Store.db.GetContext(ctx, &passwords, "SELECT COUNT(*) FROM user_password WHERE user_id=?", robot.ID); err != nil || passwords != 0 {
		t.Fatalf("robot received login credentials: %d %v", passwords, err)
	}
	_, _, err = f.Identity.UpdateUser(ctx, raw, robot.ID, identity.UserTag(robot), identity.ProfilePatch{DisplayName: new("independent")}, identity.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	robot, _, err = f.Identity.User(ctx, raw, robot.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Identity.ResetPassword(ctx, raw, robot.ID, identity.UserTag(robot), "robot-login-forbidden", identity.Metadata{})
	modelsExpectCode(t, err, "ROBOT_ACCOUNT_PROTECTED")
	updated, err := svc.PatchDefinition(ctx, raw, agent.ID, created.Tag, a.DefinitionPatch{Name: a.Field[string]{Set: true, Value: "Renamed robot"}})
	if err != nil {
		t.Fatal(err)
	}
	robot, _, err = f.Identity.User(ctx, raw, robot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if robot.DisplayName != "independent" {
		t.Fatal("agent unexpectedly changed independent robot name")
	}
	users, _, _, err := f.Identity.Users(ctx, raw, identity.Filter{Page: 1, PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.ID == robot.ID {
			t.Fatal("robot leaked into human user list")
		}
	}
	robots, _, _, err := f.Identity.Users(ctx, raw, identity.Filter{Page: 1, PageSize: 100, AccountType: "robot"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range robots {
		found = found || u.ID == robot.ID
	}
	if !found {
		t.Fatal("robot missing from separate directory")
	}
	collab := &collaboration.Service{Identity: f.Identity}
	for _, kind := range []collaboration.Kind{collaboration.Team, collaboration.Project} {
		obj, _, e := collab.Create(ctx, raw, kind, collaboration.Write{Code: cryptox.ID(), Name: new("Robot grant " + string(kind)), Admins: []string{fmt.Sprint(actor.User.ID)}}, identity.Metadata{})
		if e != nil {
			t.Fatal(e)
		}
		_, e = collab.Member(ctx, raw, kind, obj.ID, robot.ID, "member", obj.MembershipETag, "add", identity.Metadata{})
		modelsExpectCode(t, e, "ROBOT_MANAGED_BY_AGENT")
		if _, e = collab.SetRobotMember(ctx, raw, robot.ID, kind, obj.ID, "member", obj.MembershipETag, identity.Metadata{}); e != nil {
			t.Fatal(e)
		}
		page, _, e := collab.RobotResources(ctx, raw, robot.ID, kind, collaboration.Query{Page: 1, Size: 100})
		if e != nil {
			t.Fatal(e)
		}
		var granted *collaboration.Resource
		for i := range page.Items {
			if page.Items[i].ID == obj.ID {
				granted = &page.Items[i]
			}
		}
		if granted == nil || !granted.IsMember || granted.Role != "member" {
			t.Fatal("managed robot grant was not projected")
		}
		_, e = collab.Member(ctx, raw, kind, obj.ID, robot.ID, "", granted.MembershipETag, "remove", identity.Metadata{})
		modelsExpectCode(t, e, "ROBOT_MANAGED_BY_AGENT")
		if _, e = collab.SetRobotMember(ctx, raw, robot.ID, kind, obj.ID, "", granted.MembershipETag, identity.Metadata{}); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = svc.DeleteDefinition(ctx, raw, agent.ID, updated.Tag, cryptox.ID()); err != nil {
		t.Fatal(err)
	}
	account, _, err = f.Identity.User(ctx, raw, robot.ID)
	if err != nil || account.BoundAgentCount != 1 || account.ManagedAgentID == nil || *account.ManagedAgentID != peer.ID {
		t.Fatal("deleted assistant still counted", err)
	}
	remaining, err := svc.GetDefinition(ctx, raw, peer.ID)
	if err != nil || *remaining.Data.(*a.Definition).PoolCapacity != 3 {
		t.Fatal("removing assistant changed peer pool", err)
	}
	var retained bool
	if err = f.Store.db.GetContext(ctx, &retained, "SELECT EXISTS(SELECT 1 FROM agent a JOIN `user` u ON u.id=a.robot_user_id WHERE a.id=? AND a.deleted_at IS NOT NULL AND u.deleted_at IS NULL AND u.status='active' AND a.robot_user_id=?)", agent.ID, robot.ID); err != nil || !retained {
		t.Fatalf("deleted identity binding was not retained: %v", err)
	}
}

func createTestRobot(t *testing.T, f *agentIntegrationFixture) *identity.User {
	t.Helper()
	robot, _, err := f.Identity.CreateRobot(f.Context, f.AdminToken, identity.RobotCreate{Username: "robot_" + cryptox.ID()[:20], DisplayName: "独立机器人"}, identity.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	return robot
}
