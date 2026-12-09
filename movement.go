package viamchess

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/golang/geo/r3"

	"github.com/corentings/chess/v2"

	"go.viam.com/rdk/grpc"
	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/services/motion"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/vision/viscapture"
	"go.viam.com/utils/trace"
)

func (s *viamChessChess) movePiece(ctx context.Context, data viscapture.VisCapture, theState *state, from, to string, m *chess.Move, board *chess.Board) error {
	return s.movePieceWithPickupZ(ctx, data, theState, from, to, m, board, 0)
}

func (s *viamChessChess) pickupZForPieceType(pt chess.PieceType) float64 {
	if pt == chess.King || pt == chess.Queen {
		return s.conf.grabZTall()
	}
	return s.conf.grabZ()
}

// pickupZOverride <= 0 means auto-detect from theState/board (matches movePiece).
// Pass a positive value when the source isn't expressible as a chess.Board square
// (e.g., a graveyard slot during undo).
func (s *viamChessChess) movePieceWithPickupZ(ctx context.Context, data viscapture.VisCapture, theState *state, from, to string, m *chess.Move, board *chess.Board, pickupZOverride float64) error {
	s.movePieceStatus.Add(1)
	defer s.movePieceStatus.Add(-1)

	ctx, span := trace.StartSpan(ctx, "movePiece")
	defer span.End()

	s.logger.Infof("movePiece called: %s -> %s", from, to)
	s.updateBoardZ(data)
	if to != "-" && to[0] != 'X' {
		occupied := false
		var capturedPiece chess.Piece
		if theState != nil {
			sq := chess.NewSquare(chess.File(to[0]-'a'), chess.Rank(to[1]-'1'))
			capturedPiece = theState.game.Position().Board().Piece(sq)
			occupied = capturedPiece != chess.NoPiece
		} else if len(data.Objects) > 0 {
			o := s.findObject(data, to)
			if o == nil {
				return fmt.Errorf("can't find object for: %s", to)
			}
			occupied = !strings.HasSuffix(o.Geometry.Label(), "-0")
		}

		if occupied {
			s.logger.Infof("position %s already has a piece, will move to graveyard", to)
			err := s.movePiece(ctx, data, theState, to, "-", nil, nil)
			if err != nil {
				return fmt.Errorf("can't move piece out of the way: %w", err)
			}
			if theState != nil {
				if capturedPiece.Color() == chess.White {
					theState.whiteGraveyard = append(theState.whiteGraveyard, int(capturedPiece))
				} else {
					theState.blackGraveyard = append(theState.blackGraveyard, int(capturedPiece))
				}
			}
		}
	}

	grabZ := s.conf.grabZ()
	grabZTall := s.conf.grabZTall()

	var pieceBoard *chess.Board
	if theState != nil {
		pieceBoard = theState.game.Position().Board()
	} else if board != nil {
		pieceBoard = board
	}

	pickupZ := grabZ
	if pickupZOverride > 0 {
		pickupZ = pickupZOverride
	} else {
		if pieceBoard != nil && len(from) == 2 {
			sq := chess.NewSquare(chess.File(from[0]-'a'), chess.Rank(from[1]-'1'))
			pt := pieceBoard.Piece(sq).Type()
			if pt == chess.King || pt == chess.Queen {
				pickupZ = grabZTall
			}
		}
		// extraQueenGraveyardSlot always holds a queen (see promotion.go).
		if from == fmt.Sprintf("XW%d", extraQueenGraveyardSlot) || from == fmt.Sprintf("XB%d", extraQueenGraveyardSlot) {
			pickupZ = grabZTall
		}
	}

	{
		xy, err := s.getSquareXY(from, data)
		if err != nil {
			return err
		}

		err = s.setupGripper(ctx)
		if err != nil {
			return err
		}

		err = s.moveGripper(ctx, r3.Vector{X: xy.X, Y: xy.Y, Z: s.conf.safeZ()})
		if err != nil {
			return err
		}

		grabPos := r3.Vector{X: xy.X, Y: xy.Y, Z: pickupZ}

		tryGrab := func(pos r3.Vector) (bool, error) {
			if err := s.setupGripper(ctx); err != nil {
				return false, err
			}
			time.Sleep(500 * time.Millisecond)
			if err := s.moveGripperWithTheta(ctx, pos, pickupThetaFor(pieceBoard, from)); err != nil {
				return false, err
			}
			return s.myGrab(ctx)
		}

		got, err := tryGrab(grabPos)
		if err != nil {
			return err
		}
		if !got {
			s.logger.Warnf("grab failed at %s, retrying +20mm X", from)
			got, err = tryGrab(r3.Vector{X: grabPos.X + 20, Y: grabPos.Y, Z: grabPos.Z})
			if err != nil {
				return err
			}
		}
		if !got {
			return errExec(fmt.Errorf("couldn't grab piece at %s after 2 attempts", from))
		}

		err = s.moveGripper(ctx, r3.Vector{X: xy.X, Y: xy.Y, Z: s.conf.safeZ()})
		if err != nil {
			return err
		}
	}

	{
		var destXY r3.Vector
		if to == "-" {
			// Slot 0 is reserved for the promotion spare queen; captures use 1+.
			// Without theState we can read color from the camera label
			// ("<sq>-1" = white, "<sq>-2" = black) but not the slot count, so we
			// default to slot 1 — cmd.Go is the bookkeeper for accumulation.
			colorIdx, isWhite := 1, false
			if theState != nil && len(from) == 2 {
				sq := chess.NewSquare(chess.File(from[0]-'a'), chess.Rank(from[1]-'1'))
				piece := theState.game.Position().Board().Piece(sq)
				isWhite = piece.Color() == chess.White
				if isWhite {
					colorIdx = len(theState.whiteGraveyard) + 1
				} else {
					colorIdx = len(theState.blackGraveyard) + 1
				}
			} else if len(from) == 2 && len(data.Objects) > 0 {
				if o := s.findObject(data, from); o != nil {
					label := o.Geometry.Label()
					if !strings.HasSuffix(label, "-0") && len(label) > 0 {
						switch label[len(label)-1] {
						case '1':
							isWhite = true
						case '2':
							isWhite = false
						}
					}
				}
			}
			center, err := s.graveyardPosition(data, colorIdx, isWhite)
			if err != nil {
				return err
			}
			destXY = r3.Vector{X: center.X, Y: center.Y}
		} else if len(to) > 0 && to[0] == 'X' {
			center, err := s.getCenterFor(data, to, theState)
			if err != nil {
				return err
			}
			destXY = r3.Vector{X: center.X, Y: center.Y}
		} else {
			var err error
			destXY, err = s.getSquareXY(to, data)
			if err != nil {
				return err
			}
		}

		err := s.moveGripper(ctx, r3.Vector{X: destXY.X, Y: destXY.Y, Z: s.conf.safeZ()})
		if err != nil {
			return err
		}

		err = s.moveGripperWithTheta(ctx, r3.Vector{X: destXY.X, Y: destXY.Y, Z: pickupZ}, pickupThetaFor(pieceBoard, to))
		if err != nil {
			return err
		}

		if err := s.releasePiece(ctx); err != nil {
			return err
		}

		err = s.moveGripper(ctx, r3.Vector{X: destXY.X, Y: destXY.Y, Z: s.conf.safeZ()})
		if err != nil {
			return err
		}
	}

	return nil
}

func (s *viamChessChess) goToStart(ctx context.Context) error {
	ctx, span := trace.StartSpan(ctx, "goToStart")
	defer span.End()

	// pose-start moves the joints straight there, without the planner, so
	// from low over the board that sweep can hit the board or table. Lift
	// straight up through the planner first.
	if err := s.liftBeforeStart(ctx); err != nil {
		return err
	}

	err := s.poseStart.SetPosition(ctx, 2, nil)
	if err != nil {
		return errExec(err)
	}
	err = s.gripper.Open(ctx, nil)
	if err != nil {
		return errExec(err)
	}

	time.Sleep(time.Millisecond * 250)

	s.startPose, err = s.rfs.GetPose(ctx, s.conf.Gripper, "world", nil, nil)
	if err != nil {
		return errExec(err)
	}

	return nil
}

// liftBeforeStart moves the gripper straight up to safe-z above the board,
// through the motion planner, when it's below that and not already at the
// start pose.
func (s *viamChessChess) liftBeforeStart(ctx context.Context) error {
	cur, err := s.rfs.GetPose(ctx, s.conf.Gripper, "world", nil, nil)
	if err != nil {
		return errExec(err)
	}
	p := cur.Pose().Point()
	if s.startPose != nil && p.Sub(s.startPose.Pose().Point()).Norm() < liftSkipNearStartMm {
		return nil
	}
	if s.conf.BoardRelativeZ && !s.boardZKnown {
		s.logger.Warnf("board height unknown, can't lift before going to start")
		return nil
	}
	off, err := s.zOffset()
	if err != nil {
		return err
	}
	safe := off + s.conf.safeZ()
	if p.Z >= safe-liftToleranceMm {
		return nil
	}
	up := spatialmath.NewPose(r3.Vector{X: p.X, Y: p.Y, Z: safe}, cur.Pose().Orientation())
	myConstraints := &motionplan.Constraints{}
	myConstraints.AddOrientationConstraint(motionplan.OrientationConstraint{OrientationToleranceDegs: 45})
	s.logger.Infof("lifting %s from z=%.0f to %.0f before going to start", s.conf.Gripper, p.Z, safe)
	if _, err := s.motion.Move(ctx, motion.MoveReq{
		ComponentName: s.conf.Gripper,
		Destination:   referenceframe.NewPoseInFrame("world", up),
		Constraints:   myConstraints,
	}); err != nil {
		return errExec(fmt.Errorf("can't lift before going to start: %w", err))
	}
	return nil
}

const (
	liftSkipNearStartMm = 30.0
	liftToleranceMm     = 20.0
)

func (s *viamChessChess) setupGripper(ctx context.Context) error {
	ctx, span := trace.StartSpan(ctx, "setupGripper")
	defer span.End()

	if s.conf.standardGripper() {
		return errExec(s.openPartway(ctx))
	}
	_, err := s.arm.DoCommand(ctx, map[string]interface{}{"move_gripper": s.conf.gripperOpenPos()})
	return errExec(err)
}

// xarmGripperFullOpen is the xArm gripper's fully open position, the scale gripper-open-pos is in.
const xarmGripperFullOpen = 850.0

// openPartway opens a standard gripper only as far as gripper-open-pos does on the xArm (about half by
// default), so the fingers clear the neighbouring pieces on the way down. Grippers without percent-open
// support just Open.
func (s *viamChessChess) openPartway(ctx context.Context) error {
	pct := math.Min(1, math.Max(0, s.conf.gripperOpenPos()/xarmGripperFullOpen))
	err := s.gripper.SetPercentOpen(ctx, pct, nil)
	if err != nil && grpc.IsUnimplementedError(err) {
		return s.gripper.Open(ctx, nil)
	}
	return err
}

// releasePiece opens the gripper over the destination.
func (s *viamChessChess) releasePiece(ctx context.Context) error {
	if s.conf.standardGripper() {
		return errExec(s.openPartway(ctx))
	}
	_, err := s.gripper.DoCommand(ctx, map[string]interface{}{"set": s.conf.gripperOpenPos()})
	return errExec(err)
}

// boardSurfaceZ is the board surface height in world z, when the
// piece-finder's point clouds are in a frame whose z is up. It's the median
// center z of the empty squares when at least 4 are seen. From a low, far
// camera the finder can call every square occupied, so otherwise it's the
// median of each square's lowest point (the board shows around every piece).
func boardSurfaceZ(data viscapture.VisCapture) (float64, bool) {
	var empty, lows []float64
	for _, o := range data.Objects {
		if o == nil || o.Geometry == nil {
			continue
		}
		md := o.MetaData()
		if strings.HasSuffix(o.Geometry.Label(), "-0") {
			empty = append(empty, md.Center().Z)
		}
		if o.Size() > 0 {
			lows = append(lows, md.MinZ)
		}
	}
	zs := empty
	if len(zs) < 4 {
		zs = lows
	}
	if len(zs) < 4 {
		return 0, false
	}
	sort.Float64s(zs)
	return zs[len(zs)/2], true
}

// updateBoardZ refreshes boardZ from a capture, for board-relative-z.
func (s *viamChessChess) updateBoardZ(data viscapture.VisCapture) {
	if !s.conf.BoardRelativeZ {
		return
	}
	if z, ok := boardSurfaceZ(data); ok {
		if !s.boardZKnown || math.Abs(z-s.boardZ) > 5 {
			s.logger.Infof("board surface at world z=%.1f", z)
		}
		s.boardZ, s.boardZKnown = z, true
	}
}

// zOffset is what to add to a board-relative height to get world z.
func (s *viamChessChess) zOffset() (float64, error) {
	if !s.conf.BoardRelativeZ {
		return 0, nil
	}
	if !s.boardZKnown {
		return 0, errExec(fmt.Errorf("board-relative-z is set but the board surface height isn't known yet (no empty squares seen)"))
	}
	return s.boardZ, nil
}

// pickupThetaOffset is added to the wrist (6th joint) Theta when descending to
// grab or place a piece. The gripper points straight down (OZ:-1), so Theta
// spins the final joint about vertical.
const pickupThetaOffset = 25

// pickupThetaFor returns pickupThetaOffset only when sq is in the highest four
// ranks (5-8) AND an adjacent-file square on the same rank holds a tall piece
// (King or Queen) that the wrist must spin to clear. Nearer ranks, non-board
// targets (graveyard "-", "X..." slots), and a nil board all use 0.
func pickupThetaFor(board *chess.Board, sq string) float64 {
	if len(sq) != 2 || sq[1] < '5' || sq[1] > '8' || board == nil {
		return 0
	}
	file := int(sq[0] - 'a')
	rank := chess.Rank(sq[1] - '1')
	for _, df := range []int{-1, 1} {
		f := file + df
		if f < 0 || f > 7 {
			continue
		}
		pt := board.Piece(chess.NewSquare(chess.File(f), rank)).Type()
		if pt == chess.King || pt == chess.Queen {
			return pickupThetaOffset
		}
	}
	return 0
}

func (s *viamChessChess) moveGripper(ctx context.Context, p r3.Vector) error {
	return s.moveGripperWithTheta(ctx, p, 0)
}

func (s *viamChessChess) moveGripperWithTheta(ctx context.Context, p r3.Vector, thetaOffset float64) error {
	ctx, span := trace.StartSpan(ctx, "moveGripper")
	defer span.End()

	if s.startPose == nil {
		return errExec(fmt.Errorf("no start pose yet: go to pose-start before moving the gripper"))
	}
	off, err := s.zOffset()
	if err != nil {
		return err
	}
	p.Z += off

	orientation := &spatialmath.OrientationVectorDegrees{
		OZ:    -1,
		Theta: s.startPose.Pose().Orientation().OrientationVectorDegrees().Theta - 180 + thetaOffset,
	}

	if !s.conf.NoOrientationTweaks {
		if p.X > 300 {
			orientation.OX = (p.X - 300) / 1000
		}

		if p.Y < -300 {
			orientation.OY = (p.Y + 300) / 300
			orientation.OX += .2
		}
	}

	myPose := spatialmath.NewPose(p, orientation)
	myConstraints := &motionplan.Constraints{}
	myConstraints.AddOrientationConstraint(motionplan.OrientationConstraint{OrientationToleranceDegs: 45})
	_, err = s.motion.Move(ctx, motion.MoveReq{
		ComponentName: s.conf.Gripper,
		Destination:   referenceframe.NewPoseInFrame("world", myPose),
		Constraints:   myConstraints,
	})
	if err != nil {
		return errExec(fmt.Errorf("can't move to %v: %w", myPose, err))
	}
	return nil
}

func (s *viamChessChess) myGrab(ctx context.Context) (bool, error) {
	got, err := s.gripper.Grab(ctx, nil)
	if err != nil {
		return false, errExec(err)
	}
	if s.conf.standardGripper() {
		return got, nil
	}

	time.Sleep(300 * time.Millisecond)

	res, err := s.arm.DoCommand(ctx, map[string]interface{}{"get_gripper": true})
	if err != nil {
		return false, errExec(err)
	}

	p, ok := res["gripper_position"].(float64)
	if !ok {
		return false, errExec(fmt.Errorf("Why is get_gripper weird %v", res))
	}

	s.logger.Debugf("gripper res: %v", res)

	if p < 20 && got {
		s.logger.Warnf("grab said we got, but i think no res: %v", res)
		return false, nil
	}

	return got, nil
}
