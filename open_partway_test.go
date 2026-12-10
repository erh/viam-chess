package viamchess

import (
	"context"
	"testing"

	"go.viam.com/rdk/grpc"
	"go.viam.com/rdk/testutils/inject"
)

func TestOpenPartway(t *testing.T) {
	g := inject.NewGripper("gripper")
	var pct float64
	opened := false
	g.SetPercentOpenFunc = func(ctx context.Context, p float64, extra map[string]interface{}) error {
		pct = p
		return nil
	}
	g.OpenFunc = func(ctx context.Context, extra map[string]interface{}) error {
		opened = true
		return nil
	}
	s := &viamChessChess{conf: &ChessConfig{GripperAPI: "standard"}, gripper: g}
	if err := s.openPartway(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pct < 0.52 || pct > 0.54 || opened {
		t.Fatalf("default should open about 450/850, got %v (opened=%v)", pct, opened)
	}

	// A gripper without percent-open support just opens.
	g.SetPercentOpenFunc = func(ctx context.Context, p float64, extra map[string]interface{}) error {
		return grpc.UnimplementedError
	}
	if err := s.openPartway(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !opened {
		t.Fatal("expected Open fallback")
	}
}
