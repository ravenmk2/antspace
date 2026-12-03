package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/ravenmk2/antspace/internal/agentcore"
	"github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
)

func publishProjectActivity(store identity.Provider) papi.OperationHandler {
	return func(ctx context.Context, x agentcore.ExecutionContext, call agentcore.ID, raw json.RawMessage) (json.RawMessage, error) {
		var w collaboration.PublishActivity
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, &papi.Failure{Code: papi.InvalidArguments}
		}
		id, err := collaboration.PublishProjectActivity(ctx, store, x, call, w)
		if err != nil {
			var failure *httpx.Error
			if errors.As(err, &failure) {
				if len(failure.Details) > 0 {
					d := failure.Details[0]
					return nil, &papi.Failure{Code: papi.InvalidArguments, Field: "/args/" + d.Field, Constraint: d.Code}
				}
				no := false
				return nil, &platformOperationFailure{toolObservation("failed", failure.Code, failure.Message, &no)}
			}
			return nil, &platformOperationFailure{toolObservation("outcome_unknown", "ACTIVITY_RESULT_UNKNOWN", "未确认发布结果。重试同一汇报时请复用原幂等键。", nil)}
		}
		return json.Marshal(map[string]string{"activity_id": strconv.FormatUint(id, 10)})
	}
}
