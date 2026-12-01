package callback

import (
	"context"
	"encoding/json/jsontext"
	"fmt"

	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/chanrpc"
)

// Approval validates and forwards an external approval decision to the worker.
func Approval(ctx context.Context, payload jsontext.Value) error {
	message, err := iproto.DecodeApproval(payload)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return chanrpc.Submit(ctx, message)
}
