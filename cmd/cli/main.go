package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	"os"
	"regexp"
	"strconv"
	"strings"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/rimage"
	generic "go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/vision/viscapture"

	"github.com/erh/vmodutils"

	"viamchess"
)

func main() {
	err := realMain()
	if err != nil {
		panic(err)
	}
}

func realMain() error {
	ctx := context.Background()
	logger := logging.NewLogger("cli")

	host := flag.String("host", "", "host")
	debug := flag.Bool("debug", false, "")
	cmd := flag.String("cmd", "", "command to execute (move, go, reset, wipe, difficulty, play-fen, etc..)")

	from := flag.String("from", "", "")
	to := flag.String("to", "", "")
	n := flag.Int("n", 1, "")
	fenFile := flag.String("fen-file", "", "path to PGN file for play-fen command")
	difficulty := flag.String("difficulty", "", "named difficulty for difficulty command: beginner, intermediate, advanced, expert, impossible")
	elo := flag.Int("elo", 0, "numeric ELO for difficulty command (alternative to -difficulty)")
	on := flag.Bool("on", false, "auto on/off for `auto` command")
	mode := flag.Int("mode", -1, "mode for the `mode` command: 0 start, 1 pause, 2 vs human, 3 vs self, 4 teaching")

	// Names of the machine's resources.
	armName := flag.String("arm", "arm", "arm name")
	gripperName := flag.String("gripper", "gripper", "gripper name")
	camName := flag.String("cam", "cam", "camera name")
	pieceFinderName := flag.String("piece-finder", "piece-finder", "piece-finder vision service name")
	poseStart := flag.String("pose-start", "hack-pose-look-straight-down", "name of the switch that moves to the start pose")
	motionName := flag.String("motion", "", "motion service name (default builtin)")

	// Options for rigs other than the xArm one; see the chess config.
	boardRelativeZ := flag.Bool("board-relative-z", false, "measure heights from the board rather than world z = 0")
	gripperAPI := flag.String("gripper-api", "", "xarm (default) or standard")
	noOrientationTweaks := flag.Bool("no-orientation-tweaks", false, "turn off the xArm rig's extra gripper tilt")
	flag.Parse()

	if *debug {
		logger.SetLevel(logging.DEBUG)
	}

	if *host == "" {
		return fmt.Errorf("need a host")
	}

	if *cmd == "" {
		return fmt.Errorf("need command")
	}

	machine, err := vmodutils.ConnectToHostFromCLIToken(ctx, *host, logger)
	if err != nil {
		return err
	}
	defer machine.Close(ctx)

	deps, err := vmodutils.MachineToDependencies(machine)
	if err != nil {
		return err
	}

	if *cmd == "capture-board" {
		return captureBoard(ctx, deps, *camName, logger)
	}

	if *cmd == "capture-board-pieces" {
		return captureBoardWithPieces(ctx, deps, *camName, logger)
	}

	if *cmd == "piece-finder" {
		pf, err := viamchess.NewPieceFinder(ctx, deps, generic.Named("foo"), &viamchess.PieceFinderConfig{Input: *camName}, logger)
		if err != nil {
			return err
		}
		all, err := pf.CaptureAllFromCamera(ctx, *camName, viscapture.CaptureOptions{},
			map[string]interface{}{"debug": true, "save": true})
		if err != nil {
			return err
		}
		logger.Infof("Detections    : %d %v", len(all.Detections), all.Detections)
		logger.Infof("Classification: %d %v", len(all.Classifications), all.Classifications)
		logger.Infof("Objects       : %d %v", len(all.Objects), all.Objects)

		if *from != "" {
			for _, o := range all.Objects {
				if strings.HasPrefix(o.Geometry.Label(), *from) {
					logger.Infof("%s : %v", *from, viamchess.GetPickupCenter(o))
					fn := fmt.Sprintf("piece-%s.pcd", *from)
					if f, err := os.Create(fn); err != nil {
						logger.Errorf("failed to create %s: %v", fn, err)
					} else {
						defer f.Close()
						if err = pointcloud.ToPCD(o, f, pointcloud.PCDBinary); err != nil {
							return fmt.Errorf("failed to write %s: %w", fn, err)
						}
						logger.Infof("wrote point cloud to %s", fn)
					}
				}
			}
		}
		return nil
	}

	cfg := viamchess.ChessConfig{
		PieceFinder:         *pieceFinderName,
		Arm:                 *armName,
		Gripper:             *gripperName,
		PoseStart:           *poseStart,
		Camera:              *camName,
		Motion:              *motionName,
		BoardRelativeZ:      *boardRelativeZ,
		GripperAPI:          *gripperAPI,
		NoOrientationTweaks: *noOrientationTweaks,
		CaptureDir:          "captured-data",
		VideoSaver:          "video-1",
	}
	_, _, err = cfg.Validate("")
	if err != nil {
		return err
	}

	thing, err := viamchess.NewChess(ctx, deps, generic.Named("foo"), &cfg, logger)
	if err != nil {
		return err
	}
	defer thing.Close(ctx)

	switch *cmd {
	case "move":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"move": map[string]interface{}{"from": *from, "to": *to, "n": *n},
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil
	case "hover":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"hover": *from,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "go":
		if *elo > 0 {
			if _, err := thing.DoCommand(ctx, map[string]interface{}{"difficulty": *elo}); err != nil {
				return fmt.Errorf("setting difficulty: %w", err)
			}
		} else if *difficulty != "" {
			if _, err := thing.DoCommand(ctx, map[string]interface{}{"difficulty": *difficulty}); err != nil {
				return fmt.Errorf("setting difficulty: %w", err)
			}
		}
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"go": *n,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil
	case "reset":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"reset": true,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil
	case "undo":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"undo": *n,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil
	case "wipe":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"wipe": true,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "clear-cache":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"clear-cache": true,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "difficulty":
		var payload map[string]interface{}
		switch {
		case *elo > 0:
			payload = map[string]interface{}{"difficulty": *elo}
		case *difficulty != "":
			payload = map[string]interface{}{"difficulty": *difficulty}
		default:
			return fmt.Errorf("difficulty requires -difficulty <beginner|intermediate|advanced|expert|impossible> or -elo <value>")
		}
		res, err := thing.DoCommand(ctx, payload)
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "board-snapshot":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"board-snapshot": true,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "auto":
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"auto": *on,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "mode":
		if *mode < 0 {
			return fmt.Errorf("mode requires -mode <0-4>")
		}
		res, err := thing.DoCommand(ctx, map[string]interface{}{"mode": *mode})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "mode-status":
		res, err := thing.DoCommand(ctx, map[string]interface{}{"mode-status": true})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	case "play-fen":
		if *fenFile == "" {
			return fmt.Errorf("play-fen requires --fen-file")
		}
		res, err := thing.DoCommand(ctx, map[string]interface{}{
			"play-fen": *fenFile,
		})
		if err != nil {
			return err
		}
		logger.Infof("res: %v", res)
		return nil

	default:
		return fmt.Errorf("unknown command [%s]", *cmd)
	}
}

// captureBoard fetches a single image from the configured camera, saves it as the
// next available data/boardNN.jpg, runs the board-finder on it, and appends a test
// case to board_finder_test.go using the detected corners. The new test serves both
// as a regression check and as a baseline if the corners later need manual tweaking.
func captureBoard(ctx context.Context, deps resource.Dependencies, camName string, logger logging.Logger) error {
	cam, err := camera.FromProvider(deps, camName)
	if err != nil {
		return fmt.Errorf("get camera: %w", err)
	}

	ni, _, err := cam.Images(ctx, nil, nil)
	if err != nil {
		return fmt.Errorf("camera Images: %w", err)
	}
	if len(ni) == 0 {
		return fmt.Errorf("camera returned no images")
	}
	img, err := ni[0].Image(ctx)
	if err != nil {
		return fmt.Errorf("decode image: %w", err)
	}

	const dataDir = "data"
	const testFile = "board_finder_test.go"
	const defaultTolerance = 3.5

	num, err := nextBoardNumber(dataDir)
	if err != nil {
		return err
	}

	imagePath := fmt.Sprintf("%s/board%d.jpg", dataDir, num)
	if err := rimage.WriteImageToFile(imagePath, img); err != nil {
		return fmt.Errorf("save %s: %w", imagePath, err)
	}
	logger.Infof("saved %s", imagePath)

	corners, err := viamchess.FindBoard(img)
	if err != nil {
		return fmt.Errorf("FindBoard: %w", err)
	}
	if len(corners) != 4 {
		return fmt.Errorf("FindBoard returned %d corners, expected 4", len(corners))
	}
	logger.Infof("corners: TL=%v TR=%v BR=%v BL=%v",
		corners[0], corners[1], corners[2], corners[3])

	if err := appendBoardTestCase(testFile, num, corners, defaultTolerance); err != nil {
		return fmt.Errorf("update %s: %w", testFile, err)
	}
	logger.Infof("appended board%d test case to %s", num, testFile)
	return nil
}

// nextBoardNumber returns one greater than the highest N in dataDir/boardN.jpg.
func nextBoardNumber(dataDir string) (int, error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", dataDir, err)
	}
	re := regexp.MustCompile(`^board(\d+)\.jpg$`)
	maxN := 0
	for _, e := range entries {
		m := re.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if n > maxN {
			maxN = n
		}
	}
	return maxN + 1, nil
}

// captureBoardWithPieces captures the next board image + pointcloud, runs the
// board-finder for corners and the piece detector for square contents, saves the
// captures as data/boardNN.jpg / .pcd, writes a layout to data/boardNN_pieces.txt,
// and appends a corner test case. The piece layout is auto-picked up by the
// TestBoardPiecesLayout test, so no piece-test-file edit is needed.
func captureBoardWithPieces(ctx context.Context, deps resource.Dependencies, camName string, logger logging.Logger) error {
	cam, err := camera.FromProvider(deps, camName)
	if err != nil {
		return fmt.Errorf("get camera: %w", err)
	}

	props, err := cam.Properties(ctx)
	if err != nil {
		return fmt.Errorf("camera Properties: %w", err)
	}

	ni, _, err := cam.Images(ctx, nil, nil)
	if err != nil {
		return fmt.Errorf("camera Images: %w", err)
	}
	if len(ni) == 0 {
		return fmt.Errorf("camera returned no images")
	}
	img, err := ni[0].Image(ctx)
	if err != nil {
		return fmt.Errorf("decode image: %w", err)
	}

	pc, err := cam.NextPointCloud(ctx, nil)
	if err != nil {
		return fmt.Errorf("camera NextPointCloud: %w", err)
	}

	const dataDir = "data"
	const testFile = "board_finder_test.go"
	const defaultTolerance = 3.5

	num, err := nextBoardNumber(dataDir)
	if err != nil {
		return err
	}

	imagePath := fmt.Sprintf("%s/board%d.jpg", dataDir, num)
	if err := rimage.WriteImageToFile(imagePath, img); err != nil {
		return fmt.Errorf("save %s: %w", imagePath, err)
	}
	logger.Infof("saved %s", imagePath)

	pcdPath := fmt.Sprintf("%s/board%d.pcd", dataDir, num)
	pcdFile, err := os.Create(pcdPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", pcdPath, err)
	}
	if err := pointcloud.ToPCD(pc, pcdFile, pointcloud.PCDBinary); err != nil {
		pcdFile.Close()
		return fmt.Errorf("save %s: %w", pcdPath, err)
	}
	if err := pcdFile.Close(); err != nil {
		return fmt.Errorf("close %s: %w", pcdPath, err)
	}
	logger.Infof("saved %s", pcdPath)

	corners, err := viamchess.FindBoard(img)
	if err != nil {
		return fmt.Errorf("FindBoard: %w", err)
	}
	if len(corners) != 4 {
		return fmt.Errorf("FindBoard returned %d corners, expected 4", len(corners))
	}
	logger.Infof("corners: TL=%v TR=%v BR=%v BL=%v",
		corners[0], corners[1], corners[2], corners[3])

	propsPath := fmt.Sprintf("%s/board%d_props.json", dataDir, num)
	if err := viamchess.WriteCameraProperties(propsPath, props); err != nil {
		return fmt.Errorf("save %s: %w", propsPath, err)
	}
	logger.Infof("saved %s", propsPath)

	pieces, err := viamchess.DetectBoardPieces(ctx, img, pc, props, logger)
	if err != nil {
		return fmt.Errorf("DetectBoardPieces: %w", err)
	}

	piecesPath := fmt.Sprintf("%s/board%d_pieces.txt", dataDir, num)
	if err := viamchess.WritePiecesLayout(piecesPath, pieces); err != nil {
		return fmt.Errorf("save %s: %w", piecesPath, err)
	}
	logger.Infof("saved %s", piecesPath)

	if err := appendBoardTestCase(testFile, num, corners, defaultTolerance); err != nil {
		return fmt.Errorf("update %s: %w", testFile, err)
	}
	logger.Infof("appended board%d corner test case to %s", num, testFile)
	return nil
}

// appendBoardTestCase inserts a new {inputFile, expectedCorners, tolerance} entry
// at the end of the testCases slice in board_finder_test.go. It anchors on the
// closing brace of that slice, so it does not depend on any specific neighbor entry.
func appendBoardTestCase(path string, num int, corners []image.Point, tolerance float64) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const marker = "\n\t}\n\n\tfor _, tc := range testCases"
	idx := strings.Index(string(data), marker)
	if idx < 0 {
		return fmt.Errorf("could not find testCases close marker in %s", path)
	}

	entry := fmt.Sprintf(`		{
			inputFile: "data/board%d.jpg",
			expectedCorners: []image.Point{
				{%d, %d},   // top-left
				{%d, %d},   // top-right
				{%d, %d}, // bottom-right
				{%d, %d}, // bottom-left
			},
			tolerance: %g,
		},
`,
		num,
		corners[0].X, corners[0].Y,
		corners[1].X, corners[1].Y,
		corners[2].X, corners[2].Y,
		corners[3].X, corners[3].Y,
		tolerance,
	)

	out := string(data[:idx+1]) + entry + string(data[idx+1:])
	return os.WriteFile(path, []byte(out), 0o644)
}
