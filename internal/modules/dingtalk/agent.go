package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

var ErrAuthenticationUnavailable = errors.New("robot authentication unavailable")

func ReadAuthentication(r Repository, id uint64, cipher func(string, string, bool) (string, error)) (Authentication, error) {
	sealed, err := r.Secret(id)
	if err != nil {
		return Authentication{}, err
	}
	plain, err := cipher(fmt.Sprintf("dingtalk/robot/%d/v1", id), sealed, false)
	var auth Authentication
	if err != nil || json.Unmarshal([]byte(plain), &auth) != nil || validateAuth(auth) != nil {
		return Authentication{}, ErrAuthenticationUnavailable
	}
	return auth, nil
}

func (s *Service) agentProject(ctx context.Context, auth agentcore.Authorization, work func(Repository, uint64) error) error {
	return collaboration.WithAgentProject(ctx, s.Store, auth, func(tx identity.Tx, p *collaboration.Resource, _ *identity.User) error {
		r, err := repository(tx)
		if err != nil {
			return err
		}
		return work(r, p.ID)
	})
}

type RobotSummary struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type AgentRobotPage struct {
	Items    []RobotSummary `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

func (s *Service) AgentList(ctx context.Context, auth agentcore.Authorization, query string, page, size int) (out AgentRobotPage, err error) {
	err = s.agentProject(ctx, auth, func(r Repository, pid uint64) error {
		rows, total, err := r.List(Filter{ScopeKind: "project", ScopeID: pid, UsableOnly: true, Query: query, Page: page, PageSize: size})
		if err != nil {
			return err
		}
		out = AgentRobotPage{Items: make([]RobotSummary, 0, len(rows)), Total: total, Page: page, PageSize: size}
		for _, row := range rows {
			out.Items = append(out.Items, RobotSummary{Code: row.Code, Name: row.Name, Description: row.Description})
		}
		return nil
	})
	return out, err
}

func (s *Service) AgentSend(ctx context.Context, auth agentcore.Authorization, code string, input TestInput) (Diagnostic, error) {
	if err := ValidateMessage(input); err != nil {
		return Diagnostic{}, err
	}
	var credentials Authentication
	err := s.agentProject(ctx, auth, func(r Repository, pid uint64) error {
		robot, err := r.RobotByCode("project", pid, code)
		if err != nil {
			return err
		}
		if robot == nil {
			return missing()
		}
		if !robot.Enabled {
			return httpx.E(409, "RESOURCE_DISABLED", "机器人已停用")
		}
		if !robot.HasSecret {
			return ErrAuthenticationUnavailable
		}
		credentials, err = ReadAuthentication(r, robot.ID, s.Cipher)
		return err
	})
	if err != nil {
		return Diagnostic{}, err
	}
	if ctx.Err() != nil {
		return Diagnostic{Status: "failed_before_submit"}, nil
	}
	send := s.Send
	if send == nil {
		send = SendMessage
	}
	return send(ctx, credentials, input), nil
}
