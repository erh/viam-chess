package viamchess

import (
	"fmt"
	"testing"

	"github.com/golang/geo/r3"

	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/vision"
	"go.viam.com/rdk/vision/viscapture"
)

func squareObject(t *testing.T, label string, z float64) *vision.Object {
	t.Helper()
	pc := pointcloud.NewBasicEmpty()
	for i := 0; i < 4; i++ {
		if err := pc.Set(r3.Vector{X: float64(i), Y: float64(i % 2), Z: z}, pointcloud.NewBasicData()); err != nil {
			t.Fatal(err)
		}
	}
	o, err := vision.NewObjectWithLabel(pc, label, nil)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestBoardSurfaceZ(t *testing.T) {
	var data viscapture.VisCapture
	// Occupied squares (pieces stick up) must be ignored.
	data.Objects = append(data.Objects, squareObject(t, "e2-1", 680), squareObject(t, "e7-2", 690))
	for i, z := range []float64{600, 602, 601, 650} {
		data.Objects = append(data.Objects, squareObject(t, fmt.Sprintf("a%d-0", i+3), z))
	}
	z, ok := boardSurfaceZ(data)
	if !ok {
		t.Fatal("expected a board z")
	}
	if z < 600 || z > 602.5 {
		t.Fatalf("board z %.1f, want ~601 (median, outlier 650 ignored)", z)
	}

	// Every square called occupied: fall back to the squares' lowest points.
	data.Objects = nil
	for i, z := range []float64{600, 601, 602, 603} {
		data.Objects = append(data.Objects, squareObject(t, fmt.Sprintf("a%d-1", i+1), z))
	}
	z, ok = boardSurfaceZ(data)
	if !ok || z < 600 || z > 603 {
		t.Fatalf("fallback board z %.1f %v", z, ok)
	}

	data.Objects = data.Objects[:2]
	if _, ok := boardSurfaceZ(data); ok {
		t.Fatal("expected no board z from fewer than 4 squares")
	}
}

func TestG2ConfigOptions(t *testing.T) {
	base := ChessConfig{PieceFinder: "pf", Arm: "arm", Gripper: "g", PoseStart: "ps"}

	if base.safeZ() != defaultSafeZ {
		t.Fatalf("default safe-z %v", base.safeZ())
	}
	c := base
	c.SafeZ = 120
	if c.safeZ() != 120 {
		t.Fatalf("safe-z %v", c.safeZ())
	}

	for _, api := range []string{"", "xarm", "standard"} {
		c := base
		c.GripperAPI = api
		if _, _, err := c.Validate("x"); err != nil {
			t.Fatalf("gripper-api %q: %v", api, err)
		}
		if c.standardGripper() != (api == "standard") {
			t.Fatalf("gripper-api %q standardGripper wrong", api)
		}
	}
	c = base
	c.GripperAPI = "robotiq"
	if _, _, err := c.Validate("x"); err == nil {
		t.Fatal("expected an error for an unknown gripper-api")
	}

	deps, _, err := base.Validate("x")
	if err != nil || !contains(deps, "rdk:service:motion/builtin") {
		t.Fatalf("default motion dep: %v %v", deps, err)
	}
	c = base
	c.Motion = "motion-safe"
	deps, _, err = c.Validate("x")
	if err != nil || !contains(deps, "rdk:service:motion/motion-safe") || contains(deps, "rdk:service:motion/builtin") {
		t.Fatalf("motion dep: %v %v", deps, err)
	}

	c = base
	c.Engine = "none"
	if !c.engineDisabled() || base.engineDisabled() {
		t.Fatal("engineDisabled wrong")
	}
}

func TestZOffset(t *testing.T) {
	s := &viamChessChess{conf: &ChessConfig{}}
	if off, err := s.zOffset(); err != nil || off != 0 {
		t.Fatalf("no board-relative-z: %v %v", off, err)
	}
	s.conf.BoardRelativeZ = true
	if _, err := s.zOffset(); err == nil {
		t.Fatal("expected an error before the board z is known")
	}
	s.boardZ, s.boardZKnown = 601, true
	if off, err := s.zOffset(); err != nil || off != 601 {
		t.Fatalf("board-relative-z: %v %v", off, err)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
