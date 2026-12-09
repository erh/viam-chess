package viamchess

import (
	"fmt"
	"image"
	"math"
	"math/rand"
	"os"

	"github.com/golang/geo/r3"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/pointcloud"
)

// The oblique classifier is for cameras that look at the board from the side
// (a robot's head camera) rather than from overhead. Square rectangles in the
// image don't line up with what's on a square there: a piece's top lands in
// the image over the square behind it, and camera-frame z isn't height. So it
// fits the board plane in 3D, measures every point's height above it, and
// drops each point straight down onto the plane to find which square it is
// over.

const (
	obliquePlaneInlierMm = 6.0   // RANSAC inlier distance for the board plane
	obliquePieceMinMm    = 8.0   // a point this far above the board is a piece
	obliquePieceMaxMm    = 150.0 // and not more (arms, hands, noise)
	obliqueTiltDeg       = 20.0  // boards tilted more than this to the camera use this classifier
	obliqueCellMargin    = 0.12  // ignore points this close to a square's edge (fraction of a square)
	obliqueMinPiecePts   = 2     // piece points a square needs to count as occupied
	pieceVoteRadius      = 3     // pixels around each piece point to look at
)

var debugOblique = os.Getenv("DEBUG_OBLIQUE") != ""

// boardHomography maps board coordinates (u along corners[0]->corners[1],
// v along corners[0]->corners[3], both 0..8) to image pixels.
func boardHomography(corners []image.Point) (homography, bool) {
	idx := []latticeIdx{{0, 0}, {8, 0}, {8, 8}, {0, 8}}
	pts := make([][2]float64, 4)
	for i, c := range corners {
		pts[i] = [2]float64{float64(c.X), float64(c.Y)}
	}
	return fitHomography(idx, pts)
}

type obliqueSquare struct {
	boardPts, piecePts int
	whiteVotes         int
	blackVotes         int
	maxH               float64
	color              int
}

// obliquePlane is n·p = d, with n pointing toward the camera.
type obliquePlane struct {
	n r3.Vector
	d float64
}

func (pl obliquePlane) height(p r3.Vector) float64 { return pl.n.Dot(p) - pl.d }

// tiltDeg is the angle between the board's normal and the camera's view axis.
func (pl obliquePlane) tiltDeg() float64 {
	return math.Acos(math.Min(1, math.Abs(pl.n.Z))) * 180 / math.Pi
}

// fitBoardPlane finds the dominant plane among pts by RANSAC, then refines it
// by least squares on the inliers.
func fitBoardPlane(pts []r3.Vector) (obliquePlane, bool) {
	if len(pts) < 50 {
		return obliquePlane{}, false
	}
	rng := rand.New(rand.NewSource(1))
	best, bestN := obliquePlane{}, 0
	for range 300 {
		a, b, c := pts[rng.Intn(len(pts))], pts[rng.Intn(len(pts))], pts[rng.Intn(len(pts))]
		n := b.Sub(a).Cross(c.Sub(a))
		if n.Norm() < 1e-6 {
			continue
		}
		n = n.Normalize()
		pl := obliquePlane{n, n.Dot(a)}
		cnt := 0
		for _, p := range pts {
			if math.Abs(pl.height(p)) < obliquePlaneInlierMm {
				cnt++
			}
		}
		if cnt > bestN {
			best, bestN = pl, cnt
		}
	}
	if bestN < 30 {
		return obliquePlane{}, false
	}
	// Least squares refine: centroid + smallest-eigenvector of the covariance.
	var in []r3.Vector
	var c r3.Vector
	for _, p := range pts {
		if math.Abs(best.height(p)) < obliquePlaneInlierMm {
			in = append(in, p)
			c = c.Add(p)
		}
	}
	c = c.Mul(1 / float64(len(in)))
	var m [3][3]float64
	for _, p := range in {
		d := p.Sub(c)
		v := [3]float64{d.X, d.Y, d.Z}
		for i := range 3 {
			for j := range 3 {
				m[i][j] += v[i] * v[j]
			}
		}
	}
	n := smallestEigenvector(m, best.n)
	pl := obliquePlane{n, n.Dot(c)}
	// Point the normal toward the camera (origin).
	if pl.height(r3.Vector{}) < 0 {
		pl = obliquePlane{n.Mul(-1), -pl.d}
	}
	return pl, true
}

// smallestEigenvector of a symmetric 3x3 matrix, by inverse power iteration
// started from guess.
func smallestEigenvector(m [3][3]float64, guess r3.Vector) r3.Vector {
	// Shift so the matrix is well conditioned; solve (m + eps I) x = v.
	tr := m[0][0] + m[1][1] + m[2][2]
	eps := 1e-9 * (tr + 1)
	a := m
	for i := range 3 {
		a[i][i] += eps
	}
	v := guess.Normalize()
	for range 20 {
		x, ok := solve3(a, v)
		if !ok {
			break
		}
		if x.Norm() == 0 {
			break
		}
		v = x.Normalize()
	}
	return v
}

func solve3(a [3][3]float64, b r3.Vector) (r3.Vector, bool) {
	det := a[0][0]*(a[1][1]*a[2][2]-a[1][2]*a[2][1]) -
		a[0][1]*(a[1][0]*a[2][2]-a[1][2]*a[2][0]) +
		a[0][2]*(a[1][0]*a[2][1]-a[1][1]*a[2][0])
	if math.Abs(det) < 1e-12 {
		return r3.Vector{}, false
	}
	bv := [3]float64{b.X, b.Y, b.Z}
	var x [3]float64
	for k := range 3 {
		t := a
		for i := range 3 {
			t[i][k] = bv[i]
		}
		x[k] = (t[0][0]*(t[1][1]*t[2][2]-t[1][2]*t[2][1]) -
			t[0][1]*(t[1][0]*t[2][2]-t[1][2]*t[2][0]) +
			t[0][2]*(t[1][0]*t[2][1]-t[1][1]*t[2][0])) / det
	}
	return r3.Vector{X: x[0], Y: x[1], Z: x[2]}, true
}

// boardPlaneFor fits the board plane to the points that project inside the
// board's corners.
func boardPlaneFor(pc pointcloud.PointCloud, props camera.Properties, corners []image.Point) (obliquePlane, bool) {
	h, ok := boardHomography(corners)
	if !ok {
		return obliquePlane{}, false
	}
	hinv, ok := h.inverse()
	if !ok {
		return obliquePlane{}, false
	}
	var pts []r3.Vector
	pc.Iterate(0, 0, func(p r3.Vector, d pointcloud.Data) bool {
		if p.Z <= 0 {
			return true
		}
		x, y, err := props.PointToPixel(p)
		if err != nil {
			return true
		}
		if u, v := hinv.apply(x, y); u > 0.2 && u < 7.8 && v > 0.2 && v < 7.8 {
			pts = append(pts, p)
		}
		return true
	})
	return fitBoardPlane(pts)
}

// classifyOblique returns, for each (col, row) cell of the board (the same
// indexing as computeSquareBounds), the square's stats and color, plus the
// point cloud of each cell (board and piece points over it).
func classifyOblique(pc pointcloud.PointCloud, img image.Image, props camera.Properties, corners []image.Point, cc classifyConfig) ([8][8]obliqueSquare, [8][8]pointcloud.PointCloud, error) {
	var out [8][8]obliqueSquare
	var cells [8][8]pointcloud.PointCloud
	for i := range 8 {
		for j := range 8 {
			cells[i][j] = pointcloud.NewBasicEmpty()
		}
	}
	h, ok := boardHomography(corners)
	if !ok {
		return out, cells, fmt.Errorf("can't fit board homography to %v", corners)
	}
	hinv, ok := h.inverse()
	if !ok {
		return out, cells, fmt.Errorf("board homography not invertible")
	}
	toBoard := func(p r3.Vector) (float64, float64, bool) {
		if p.Z <= 0 {
			return 0, 0, false
		}
		x, y, err := props.PointToPixel(p)
		if err != nil {
			return 0, 0, false
		}
		u, v := hinv.apply(x, y)
		return u, v, true
	}

	type pt struct {
		p r3.Vector
		d pointcloud.Data
	}
	var onBoard []pt
	var planePts []r3.Vector
	pc.Iterate(0, 0, func(p r3.Vector, d pointcloud.Data) bool {
		// Generous margin: a piece's top can project past the board edge.
		if u, v, ok := toBoard(p); ok && u > -2 && u < 10 && v > -2 && v < 10 {
			onBoard = append(onBoard, pt{p, d})
			if u > 0.2 && u < 7.8 && v > 0.2 && v < 7.8 {
				planePts = append(planePts, p)
			}
		}
		return true
	})
	plane, ok := fitBoardPlane(planePts)
	if !ok {
		return out, cells, fmt.Errorf("can't find the board plane (%d points over the board)", len(planePts))
	}
	if debugOblique {
		fmt.Fprintf(os.Stderr, "[oblique] plane n=%v d=%.1f from %d points\n", plane.n, plane.d, len(planePts))
	}

	for _, q := range onBoard {
		ht := plane.height(q.p)
		foot := q.p.Sub(plane.n.Mul(ht)) // dropped onto the board
		u, v, ok := toBoard(foot)
		if !ok || u < 0 || v < 0 || u >= 8 || v >= 8 {
			continue
		}
		col, row := int(u), int(v)
		fu, fv := u-float64(col), v-float64(row)
		inner := fu > obliqueCellMargin && fu < 1-obliqueCellMargin && fv > obliqueCellMargin && fv < 1-obliqueCellMargin
		sq := &out[col][row]
		switch {
		case math.Abs(ht) < obliquePlaneInlierMm:
			if inner {
				sq.boardPts++
			}
			_ = cells[col][row].Set(q.p, q.d)
		case ht >= obliquePieceMinMm && ht <= obliquePieceMaxMm && inner:
			sq.piecePts++
			if ht > sq.maxH {
				sq.maxH = ht
			}
			// The cloud's attached colors can be offset from the image
			// (depth/RGB registration), and a point near a piece's edge can
			// land on the board behind it, so look at the image around where
			// the point is and vote by pixel: dark and neutral is black
			// plastic, bright and warm is cream/white plastic, anything else
			// (blue or white-ish cool board squares) is ignored.
			if x, y, err := props.PointToPixel(q.p); err == nil {
				w, b := pieceColorVotes(img, int(x), int(y))
				sq.whiteVotes += w
				sq.blackVotes += b
			}
			_ = cells[col][row].Set(q.p, q.d)
		}
	}

	for col := range 8 {
		for row := range 8 {
			sq := &out[col][row]
			switch {
			case sq.piecePts < obliqueMinPiecePts:
				sq.color = 0
			case sq.whiteVotes >= sq.blackVotes:
				sq.color = 1
			default:
				sq.color = 2
			}
		}
	}
	if debugOblique {
		for row := 7; row >= 0; row-- {
			for col := range 8 {
				sq := out[col][row]
				fmt.Fprintf(os.Stderr, "%3d/%3d w%3d b%3d %d | ", sq.piecePts, sq.boardPts, sq.whiteVotes, sq.blackVotes, sq.color)
			}
			fmt.Fprintln(os.Stderr)
		}
	}
	return out, cells, nil
}

// inverse of a homography (as a 3x3 matrix), normalized so h33 = 1.
func (h homography) inverse() (homography, bool) {
	a, b, c := h[0], h[1], h[2]
	d, e, f := h[3], h[4], h[5]
	g, hh, i := h[6], h[7], h[8]
	det := a*(e*i-f*hh) - b*(d*i-f*g) + c*(d*hh-e*g)
	if math.Abs(det) < 1e-12 {
		return homography{}, false
	}
	inv := homography{
		(e*i - f*hh) / det, (c*hh - b*i) / det, (b*f - c*e) / det,
		(f*g - d*i) / det, (a*i - c*g) / det, (c*d - a*f) / det,
		(d*hh - e*g) / det, (b*g - a*hh) / det, (a*e - b*d) / det,
	}
	if math.Abs(inv[8]) < 1e-12 {
		return homography{}, false
	}
	for k := range inv {
		inv[k] /= inv[8]
	}
	return inv, true
}

// pieceColorVotes counts, in the 3x3 pixels around (x, y), those that look
// like white (cream) plastic and those that look like black plastic.
func pieceColorVotes(img image.Image, x, y int) (white, black int) {
	for dy := -pieceVoteRadius; dy <= pieceVoteRadius; dy++ {
		for dx := -pieceVoteRadius; dx <= pieceVoteRadius; dx++ {
			pt := image.Pt(x+dx, y+dy)
			if !pt.In(img.Bounds()) {
				continue
			}
			r16, g16, b16, _ := img.At(pt.X, pt.Y).RGBA()
			r, g, b := float64(r16>>8), float64(g16>>8), float64(b16>>8)
			br := (r + g + b) / 3
			switch {
			case br < 80 && math.Abs(r-b) < 25 && math.Abs(g-b) < 25:
				black++
			case br > 100 && r-b > 12:
				white++
			}
		}
	}
	return white, black
}
