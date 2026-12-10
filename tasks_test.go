package viamchess

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/corentings/chess/v2"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/services/task"
	"go.viam.com/rdk/vision/viscapture"
)

// fakeBoard is a board with no hardware behind it. Every method is a
// settable func; a nil func is a no-op success.
type fakeBoard struct {
	mu          sync.Mutex
	game        *chess.Game
	scan        func(ctx context.Context) error
	check       func() (*chess.Move, error)
	move        func(ctx context.Context) (*chess.Move, error)
	needsFix    bool
	scans       int
	moves       int
	needsFixSet int
}

func newFakeBoard(game *chess.Game) *fakeBoard { return &fakeBoard{game: game} }

func (f *fakeBoard) getGame(context.Context) (*state, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &state{game: f.game}, nil
}

func (f *fakeBoard) scanBoard(ctx context.Context) (viscapture.VisCapture, error) {
	f.mu.Lock()
	f.scans++
	f.mu.Unlock()
	if f.scan != nil {
		return viscapture.VisCapture{}, f.scan(ctx)
	}
	return viscapture.VisCapture{}, nil
}

func (f *fakeBoard) checkPositionForMoves(context.Context, viscapture.VisCapture) (*chess.Move, error) {
	if f.check != nil {
		return f.check()
	}
	return nil, nil
}

func (f *fakeBoard) refreshBoardCache(context.Context, viscapture.VisCapture) error { return nil }

func (f *fakeBoard) setNeedsFix(v bool, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.needsFix = v
	f.needsFixSet++
}

func (f *fakeBoard) makeAMove(ctx context.Context, _ bool) (*chess.Move, error) {
	f.mu.Lock()
	f.moves++
	f.mu.Unlock()
	if f.move != nil {
		return f.move(ctx)
	}
	return nil, nil
}

func (f *fakeBoard) goToStart(context.Context) error  { return nil }
func (f *fakeBoard) resetBoard(context.Context) error { return nil }
func (f *fakeBoard) invalidateBoardCache()            {}

func (f *fakeBoard) count(n *int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *n
}

func newTestTask(t *testing.T, b board) *chessTask {
	return &chessTask{
		logger: logging.NewTestLogger(t),
		conf:   &TaskConfig{IntervalMs: 1, MaxScanFailures: 3},
		chess:  &viamChessChess{},
		board:  b,
	}
}

func noProgress(task.Progress) {}

// gameAfter plays the given UCI moves from the start position.
func gameAfter(t *testing.T, moves ...string) *chess.Game {
	g := chess.NewGame()
	for _, m := range moves {
		if err := g.PushNotationMove(m, chess.UCINotation{}, nil); err != nil {
			t.Fatalf("bad move %q: %v", m, err)
		}
	}
	return g
}

func TestDetectHumanMoveEngineTurn(t *testing.T) {
	b := newFakeBoard(gameAfter(t, "e2e4"))
	tk := newTestTask(t, b)
	res, done, err := tk.detectHumanMove(context.Background(), chess.Black, &scanFailures{max: 3})
	if err != nil || !done || res.Outcome != OutcomeEngineTurn {
		t.Fatalf("got %+v done=%v err=%v; want engine_turn", res, done, err)
	}
	if b.count(&b.scans) != 0 {
		t.Error("must not scan the board when it is already the robot's turn")
	}
}

func TestDetectHumanMoveGameOver(t *testing.T) {
	b := newFakeBoard(gameAfter(t, "f2f3", "e7e5", "g2g4", "d8h4"))
	tk := newTestTask(t, b)
	res, done, err := tk.detectHumanMove(context.Background(), chess.Black, &scanFailures{max: 3})
	if err != nil || !done || res.Outcome != OutcomeGameOver {
		t.Fatalf("got %+v done=%v err=%v; want game_over", res, done, err)
	}
	if res.Output["is_over"] != true {
		t.Errorf("is_over = %v; want true", res.Output["is_over"])
	}
}

func TestDetectHumanMoveWaitsThenMoves(t *testing.T) {
	g := chess.NewGame()
	b := newFakeBoard(g)
	tk := newTestTask(t, b)
	failures := &scanFailures{max: 3}

	res, done, err := tk.detectHumanMove(context.Background(), chess.Black, failures)
	if err != nil || done {
		t.Fatalf("no move yet: got %+v done=%v err=%v", res, done, err)
	}
	if b.needsFix {
		t.Error("a quiet board is not needs_fix")
	}

	b.check = func() (*chess.Move, error) { return nil, errors.New("scrambled") }
	if _, done, err := tk.detectHumanMove(context.Background(), chess.Black, failures); err != nil || done {
		t.Fatalf("scrambled board must keep waiting: done=%v err=%v", done, err)
	}
	if !b.needsFix {
		t.Error("a board that maps to no legal move sets needs_fix")
	}

	b.check = func() (*chess.Move, error) {
		m := g.ValidMoves()[0]
		if err := g.Move(&m, nil); err != nil {
			return nil, err
		}
		return &m, nil
	}
	res, done, err = tk.detectHumanMove(context.Background(), chess.Black, failures)
	if err != nil || !done || res.Outcome != OutcomeMoved {
		t.Fatalf("got %+v done=%v err=%v; want moved", res, done, err)
	}
	if b.needsFix {
		t.Error("a detected move clears needs_fix")
	}
	if res.Output["move"] == nil || res.Output["turn"] != "black" {
		t.Errorf("output = %v; want move and turn=black", res.Output)
	}
}

func TestDetectHumanMoveToleratesScanFailuresUpToLimit(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	b.scan = func(context.Context) error { return errors.New("camera dead") }
	tk := newTestTask(t, b)
	failures := &scanFailures{max: 3}
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if _, done, err := tk.detectHumanMove(ctx, chess.Black, failures); err != nil || done {
			t.Fatalf("failure %d must be tolerated: done=%v err=%v", i+1, done, err)
		}
	}
	if _, _, err := tk.detectHumanMove(ctx, chess.Black, failures); err == nil {
		t.Fatal("third consecutive failure must fault")
	}

	failures = &scanFailures{max: 3}
	if _, _, err := tk.detectHumanMove(ctx, chess.Black, failures); err != nil {
		t.Fatal(err)
	}
	b.scan = nil
	if _, _, err := tk.detectHumanMove(ctx, chess.Black, failures); err != nil {
		t.Fatal(err)
	}
	if failures.n != 0 {
		t.Errorf("a successful scan resets the failure count, got %d", failures.n)
	}
}

func TestWaitHumanMoveReturnsOnCancel(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	tk := newTestTask(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := tk.waitHumanMove(ctx, map[string]interface{}{"side": "black"}, noProgress)
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitHumanMove did not return after cancel")
	}
	if b.count(&b.scans) == 0 {
		t.Error("expected at least one scan while waiting")
	}
}

func TestWatchBoardFaultsAfterConsecutiveFailures(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	b.scan = func(context.Context) error { return errors.New("camera dead") }
	tk := newTestTask(t, b)
	_, err := tk.watchBoard(context.Background(), nil, noProgress)
	if err == nil {
		t.Fatal("watch-board must fault once scans keep failing")
	}
	if got := b.count(&b.scans); got != 3 {
		t.Errorf("scans = %d; want 3 (max-scan-failures)", got)
	}
}

func TestTryEngineMoveNotMyTurn(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	tk := newTestTask(t, b)
	res, done, err := tk.tryEngineMove(context.Background(), chess.Black, false, noProgress)
	if err != nil || !done || res.Outcome != task.OutcomeDone || res.Output["moved"] != false {
		t.Fatalf("got %+v done=%v err=%v; want done with moved=false", res, done, err)
	}
	if b.count(&b.moves) != 0 {
		t.Error("must not move when it is not the robot's turn")
	}
}

func TestTryEngineMoveExecFailureIsAnError(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	b.move = func(context.Context) (*chess.Move, error) { return nil, errExec(errors.New("arm stuck")) }
	tk := newTestTask(t, b)
	_, done, err := tk.tryEngineMove(context.Background(), chess.White, false, noProgress)
	if err == nil || done || !isExecFailure(err) {
		t.Fatalf("got done=%v err=%v; want an execution failure", done, err)
	}
}

func TestTryEngineMoveBadBoardWaits(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	b.move = func(context.Context) (*chess.Move, error) { return nil, errors.New("board does not match game") }
	tk := newTestTask(t, b)
	_, done, err := tk.tryEngineMove(context.Background(), chess.White, false, noProgress)
	if err != nil || done {
		t.Fatalf("got done=%v err=%v; want keep waiting", done, err)
	}
	if !b.needsFix {
		t.Error("a board that does not match the game sets needs_fix")
	}
}

func TestTryEngineMovePlays(t *testing.T) {
	g := chess.NewGame()
	b := newFakeBoard(g)
	b.move = func(context.Context) (*chess.Move, error) {
		m := g.ValidMoves()[0]
		return &m, g.Move(&m, nil)
	}
	tk := newTestTask(t, b)
	res, done, err := tk.tryEngineMove(context.Background(), chess.White, false, noProgress)
	if err != nil || !done || res.Outcome != task.OutcomeDone || res.Output["moved"] != true {
		t.Fatalf("got %+v done=%v err=%v; want done with moved=true", res, done, err)
	}
	if res.Output["turn"] != "black" {
		t.Errorf("turn = %v; want black after white's move", res.Output["turn"])
	}
}

// A cancellation during the arm motion must not abort the move: the piece is
// in the gripper. The move finishes, then the task returns.
func TestEngineMoveCompletesInFlightMoveOnCancel(t *testing.T) {
	g := chess.NewGame()
	b := newFakeBoard(g)
	started := make(chan struct{})
	release := make(chan struct{})
	var sawCancel bool
	b.move = func(ctx context.Context) (*chess.Move, error) {
		close(started)
		<-release
		sawCancel = ctx.Err() != nil
		m := g.ValidMoves()[0]
		return &m, g.Move(&m, nil)
	}
	tk := newTestTask(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	type out struct {
		res task.Result
		err error
	}
	outc := make(chan out, 1)
	go func() {
		res, err := tk.engineMove(ctx, map[string]interface{}{"side": "white"}, noProgress)
		outc <- out{res, err}
	}()
	<-started
	cancel()
	close(release)

	select {
	case o := <-outc:
		if o.err != nil || o.res.Output["moved"] != true {
			t.Fatalf("got %+v err=%v; want the move to complete", o.res, o.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("engineMove did not return")
	}
	if sawCancel {
		t.Error("makeAMove must run on a context the cancellation does not reach")
	}
	if b.count(&b.moves) != 1 {
		t.Errorf("moves = %d; want exactly 1", b.count(&b.moves))
	}
}

// A cancellation before the move starts stops the task without moving.
func TestEngineMoveCancelledBeforeMoveDoesNotMove(t *testing.T) {
	b := newFakeBoard(chess.NewGame())
	tk := newTestTask(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := tk.engineMove(ctx, map[string]interface{}{"side": "white"}, noProgress)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v; want context.Canceled", err)
	}
	if b.count(&b.moves) != 0 {
		t.Error("must not start a move on a cancelled context")
	}
}
