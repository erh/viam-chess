package viamchess

import (
	"fmt"

	"go.viam.com/rdk/services/motion"
	"go.viam.com/rdk/services/statemachine"
)

type ChessConfig struct {
	PieceFinder string `json:"piece-finder"`

	Arm     string
	Gripper string
	Camera  string

	PoseStart string `json:"pose-start"`

	VideoSaver string `json:"video-saver"`

	Engine       string
	EngineMillis int `json:"engine-millis"`

	CaptureDir string // for vla data

	GrabZ             float64 `json:"grab-z"`              // mm, default 40
	GrabZTall         float64 `json:"grab-z-tall"`         // mm, default 80 (king/queen)
	GraveyardSpacingY float64 `json:"graveyard-spacing-y"` // mm/row, default 80
	GraveyardZ        float64 `json:"graveyard-z"`         // mm, default 60
	GripperOpenPos    float64 `json:"gripper-open-pos"`    // default 450
	// Elo sets the engine strength as a target ELO rating. Default 1500.
	Elo int `json:"elo"`

	BadDiffMaxAttempts int `json:"bad-diff-max-attempts"` // default 10

	// StateMachine is the name of the rdk:service:state_machine service that
	// drives this robot's modes by running this module's tasks. Optional: the
	// {"mode": N} and {"auto": bool} commands and the mode field need it;
	// manual commands work without it.
	StateMachine string `json:"state-machine,omitempty"`

	// Companion UI timing overrides (ms). Omit or set 0 to use built-in defaults.
	CompanionBadStateDelayMs    int `json:"companion-bad-state-delay-ms,omitempty"`
	CompanionWelcomeReviveMs    int `json:"companion-welcome-revive-ms,omitempty"`
	CompanionInCheckDismissMs   int `json:"companion-in-check-dismiss-ms,omitempty"`
	CompanionFirstMoveDismissMs int `json:"companion-first-move-dismiss-ms,omitempty"`

	// OnMoveTarget is the name of a generic service that receives a domain
	// event each time the engine plays a move:
	//   {"event": "move_made", "move": "<UCI>", "fen": "<post-FEN>", "by": "engine"}
	// Optional. Empty = no announcement. Dispatch is fire-and-forget; failures
	// are logged and never block the move. Toggle at runtime with
	// {"set_announce": true|false}.
	OnMoveTarget string `json:"on_move_target,omitempty"`

	// Options for rigs other than the original xArm table setup (e.g. a humanoid
	// like the AgiBot G2). The defaults keep the xArm behavior.

	// BoardRelativeZ measures safe-z, grab-z, grab-z-tall, graveyard-z and the
	// hover height from the board surface (found from the empty squares in the
	// piece-finder's world-frame point clouds) instead of world z = 0. Needed
	// when world z = 0 is the floor rather than the table.
	BoardRelativeZ bool `json:"board-relative-z,omitempty"`
	// SafeZ is the travel height above the board, mm. Default 200.
	SafeZ float64 `json:"safe-z,omitempty"`
	// GripperAPI is "xarm" (default: the xArm arm DoCommands move_gripper /
	// get_gripper and gripper DoCommand set) or "standard" (only the gripper
	// API: Open to release, Grab to pick up).
	GripperAPI string `json:"gripper-api,omitempty"`

	// Motion is the motion service to plan with; default "builtin". Point it at e.g. an
	// erh:vmodutils:motion-with-obstacles service to avoid what a camera sees.
	Motion string `json:"motion,omitempty"`
	// NoOrientationTweaks turns off the extra gripper tilt the xArm rig uses
	// for far (x > 300) and right-side (y < -300) squares, which only makes
	// sense in that rig's world frame.
	NoOrientationTweaks bool `json:"no-orientation-tweaks,omitempty"`
	// NoStartOnBoot skips moving to pose-start when the service is built.
	// Every command that moves pieces still goes to pose-start first.
	NoStartOnBoot bool `json:"no-start-on-boot,omitempty"`
}

func (cfg *ChessConfig) safeZ() float64 {
	if cfg.SafeZ <= 0 {
		return defaultSafeZ
	}
	return cfg.SafeZ
}

func (cfg *ChessConfig) motionName() string {
	if cfg.Motion == "" {
		return "builtin"
	}
	return cfg.Motion
}

func (cfg *ChessConfig) standardGripper() bool {
	return cfg.GripperAPI == "standard"
}

// engineDisabled reports whether engine is "none": no engine process, and
// the engine picks the first legal move.
func (cfg *ChessConfig) engineDisabled() bool {
	return cfg.Engine == "none"
}

func (cfg *ChessConfig) engine() string {
	if cfg.Engine == "" {
		return "stockfish"
	}
	return cfg.Engine
}

func (cfg *ChessConfig) engineMillis() int {
	if cfg.EngineMillis <= 0 {
		return 10
	}
	return cfg.EngineMillis
}

func (cfg *ChessConfig) grabZ() float64 {
	if cfg.GrabZ <= 0 {
		return 40.0
	}
	return cfg.GrabZ
}

func (cfg *ChessConfig) grabZTall() float64 {
	if cfg.GrabZTall <= 0 {
		return 80.0
	}
	return cfg.GrabZTall
}

func (cfg *ChessConfig) graveyardSpacingY() float64 {
	if cfg.GraveyardSpacingY <= 0 {
		return 80.0
	}
	return cfg.GraveyardSpacingY
}

func (cfg *ChessConfig) graveyardZ() float64 {
	if cfg.GraveyardZ <= 0 {
		return 60.0
	}
	return cfg.GraveyardZ
}

func (cfg *ChessConfig) gripperOpenPos() float64 {
	if cfg.GripperOpenPos <= 0 {
		return 450.0
	}
	return cfg.GripperOpenPos
}

func (cfg *ChessConfig) initialElo() int {
	if cfg.Elo <= 0 {
		return 1500
	}
	return cfg.Elo
}

func (cfg *ChessConfig) badDiffMaxAttempts() int {
	if cfg.BadDiffMaxAttempts <= 0 {
		return 10
	}
	return cfg.BadDiffMaxAttempts
}

func (cfg *ChessConfig) companionBadStateDelayMs() int {
	if cfg.CompanionBadStateDelayMs <= 0 {
		return 60_000
	}
	return cfg.CompanionBadStateDelayMs
}

func (cfg *ChessConfig) companionWelcomeReviveMs() int {
	if cfg.CompanionWelcomeReviveMs <= 0 {
		return 60_000
	}
	return cfg.CompanionWelcomeReviveMs
}

func (cfg *ChessConfig) companionInCheckDismissMs() int {
	if cfg.CompanionInCheckDismissMs <= 0 {
		return 8_000
	}
	return cfg.CompanionInCheckDismissMs
}

func (cfg *ChessConfig) companionFirstMoveDismissMs() int {
	if cfg.CompanionFirstMoveDismissMs <= 0 {
		return 8_000
	}
	return cfg.CompanionFirstMoveDismissMs
}

func (cfg *ChessConfig) Validate(path string) ([]string, []string, error) {
	if cfg.PieceFinder == "" {
		return nil, nil, fmt.Errorf("need a piece-finder")
	}
	if cfg.Arm == "" {
		return nil, nil, fmt.Errorf("need an arm")
	}
	if cfg.Gripper == "" {
		return nil, nil, fmt.Errorf("need a gripper")
	}
	if cfg.PoseStart == "" {
		return nil, nil, fmt.Errorf("need a pose-start")
	}

	deps := []string{cfg.PieceFinder, cfg.Arm, cfg.Gripper, cfg.PoseStart, motion.Named(cfg.motionName()).String()}

	if cfg.Camera != "" {
		deps = append(deps, cfg.Camera)
	}

	var optionalDeps []string
	if cfg.VideoSaver != "" {
		optionalDeps = append(optionalDeps, cfg.VideoSaver)
	}

	// OnMoveTarget is an OPTIONAL dep to avoid a circular dependency:
	// ai-responder typically depends on chess (as context_service for FEN),
	// so chess depending hard on ai-responder would deadlock the resource
	// graph. Optional dep means chess builds even if ai-responder isn't
	// ready yet; once ai-responder comes up, chess rebuilds (AlwaysRebuild)
	// and the dep resolves.
	if cfg.OnMoveTarget != "" {
		optionalDeps = append(optionalDeps, "rdk:service:generic/"+cfg.OnMoveTarget)
	}

	// StateMachine is OPTIONAL for the same reason: its tasks depend on this
	// service, so a hard dependency would be a cycle.
	if cfg.StateMachine != "" {
		optionalDeps = append(optionalDeps, statemachine.Named(cfg.StateMachine).String())
	}

	switch cfg.GripperAPI {
	case "", "xarm", "standard":
	default:
		return nil, nil, fmt.Errorf("gripper-api must be \"xarm\" or \"standard\", not %q", cfg.GripperAPI)
	}

	if cfg.CaptureDir != "" {
		if cfg.Camera == "" {
			return nil, nil, fmt.Errorf("need a cam if CaptureDir is set")
		}
	}

	return deps, optionalDeps, nil
}
