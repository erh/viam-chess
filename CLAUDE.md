# Repo notes for AI assistants

## Don't remove env-var-gated debug logging

Some files contain debug scaffolding that's toggled by an environment variable, e.g.:

```go
var debugFind = os.Getenv("DEBUG_FIND") != ""
```

and guarded `fmt.Fprintf(os.Stderr, ...)` blocks. These are **permanent tooling**, not task-scoped scratch — they're used to inspect detector internals on real images (e.g. `DEBUG_FIND=1 go test -run TestFindBoardCorners/data/board14.jpg`). Leave them in place when finishing a task. Only strip debug code that is unconditional (e.g. always-on `fmt.Println`s added mid-task).

Current debug toggles:
- `DEBUG_FIND` — `board_finder.go`, dumps best hypothesis + aligned-line details from `findBorderPair`; `board_finder_small.go`, dumps the X-corner lattice and its fit errors (and the direct 7x7 corners when the lattice is complete), the rectified corners, and writes the rectified image to `/tmp/small_warped.png`.
- `DEBUG_OBLIQUE` — `piece_finder_oblique.go`, prints the fitted board plane and a per-square grid (piece points / board points, white and black votes, color) for the oblique classifier (used automatically when the board is tilted >20° to the camera), e.g. `DEBUG_OBLIQUE=1 go test -run TestBoardPiecesLayout/board31`.
