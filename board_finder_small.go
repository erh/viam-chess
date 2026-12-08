package viamchess

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"sort"

	"go.viam.com/rdk/rimage"
)

// Small / perspective board path.
//
// findBoardGrid (the Hough + 8-interval fit) is tuned for an overhead camera
// where the board nearly fills the frame and its squares are 60+ px. When the
// board is small and seen at an angle (e.g. the AgiBot G2 head camera, ~20 px
// squares at ~45 degrees), the grid lines are too short to win Hough votes,
// their spacing changes across the board, and carpet texture outvotes them.
//
// For that case we:
//  1. find checkerboard X-corners (where four squares meet) with a ChESS-style
//     ring detector, which works at any scale and in perspective;
//  2. grow a lattice of those corners and fit a homography from lattice
//     coordinates to pixels;
//  3. warp the area around the lattice to a top-down view at the scale
//     findBoardGrid is tuned for, run findBoardGrid there (it still decides
//     where the board edges are, including extrapolation past rows hidden by
//     pieces), and map the four corners back through the homography.

const (
	// Squares at least this big go through findBoardGrid directly; it is the
	// same minimum spacing findBorderPair accepts.
	smallBoardMaxSquarePx = 30.0
	xCornerRadius         = 5
	xCornerMinResponse    = 60.0
	xCornerRelResponse    = 0.45
	xCornerMinLattice     = 12
	// xCornerFullLattice is how many of the 49 inner corners must be found to
	// take the outer corners straight from a 7x7 lattice.
	xCornerFullLattice   = 30
	latticeSnap          = 0.2 // max distance from prediction, in squares
	rectifiedSquarePx    = 64
	rectifiedHalfSquares = 6
)

type xCorner struct {
	x, y float64
	resp float64
}

type latticeIdx struct{ a, b int }

// homography maps (a, b) -> (x, y) with h[8] fixed to 1.
type homography [9]float64

func (h homography) apply(a, b float64) (float64, float64) {
	w := h[6]*a + h[7]*b + h[8]
	return (h[0]*a + h[1]*b + h[2]) / w, (h[3]*a + h[4]*b + h[5]) / w
}

// findSmallBoard returns the board corners for a small board seen in
// perspective, or ok=false when the image doesn't look like that case (no
// clear corner lattice, or squares big enough for findBoardGrid).
func findSmallBoard(img image.Image, gray [][]int) ([]image.Point, bool) {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()

	corners := detectXCorners(gray, width, height)
	lattice, pts := growLattice(corners)
	if len(lattice) < xCornerMinLattice {
		return nil, false
	}

	h, ok := fitHomography(lattice, pts)
	if !ok {
		return nil, false
	}

	// Corners next to pieces are found a few pixels off, and the warp below
	// extrapolates the fit past the lattice, so drop the worst fits and refit.
	for range 3 {
		var errs []float64
		for i, l := range lattice {
			x, y := h.apply(float64(l.a), float64(l.b))
			errs = append(errs, math.Hypot(x-pts[i][0], y-pts[i][1]))
		}
		sorted := append([]float64(nil), errs...)
		sort.Float64s(sorted)
		limit := math.Max(1.5, 2*sorted[len(sorted)/2])
		var keepIdx []latticeIdx
		var keepPts [][2]float64
		for i := range lattice {
			if errs[i] <= limit {
				keepIdx = append(keepIdx, lattice[i])
				keepPts = append(keepPts, pts[i])
			}
		}
		if len(keepIdx) == len(lattice) || len(keepIdx) < xCornerMinLattice {
			break
		}
		h2, ok := fitHomography(keepIdx, keepPts)
		if !ok {
			break
		}
		h, lattice, pts = h2, keepIdx, keepPts
	}

	// A stray X-corner past the board edge can stretch the lattice to 8 lines
	// in one direction (a chessboard has 7 inner lines). Drop the thinner end
	// row or column until the span is 7, and refit.
	for {
		lattice, pts = trimLatticeSpan(lattice, pts)
		if len(lattice) < xCornerMinLattice {
			return nil, false
		}
		h2, ok := fitHomography(lattice, pts)
		if !ok {
			return nil, false
		}
		h = h2
		a0, a1, b0, b1 := latticeSpan(lattice)
		if a1-a0 <= 6 && b1-b0 <= 6 {
			break
		}
	}

	// Typical square size in pixels, measured at the lattice centre.
	var minA, maxA, minB, maxB = math.MaxInt, math.MinInt, math.MaxInt, math.MinInt
	for _, l := range lattice {
		minA, maxA = min(minA, l.a), max(maxA, l.a)
		minB, maxB = min(minB, l.b), max(maxB, l.b)
	}
	ca := float64(minA+maxA) / 2
	cb := float64(minB+maxB) / 2
	x0, y0 := h.apply(ca, cb)
	x1, y1 := h.apply(ca+1, cb)
	x2, y2 := h.apply(ca, cb+1)
	square := (math.Hypot(x1-x0, y1-y0) + math.Hypot(x2-x0, y2-y0)) / 2

	if debugFind {
		fmt.Fprintf(os.Stderr, "[small] xcorners=%d lattice=%d a=[%d,%d] b=[%d,%d] square=%.1fpx\n",
			len(corners), len(lattice), minA, maxA, minB, maxB, square)
		for i, l := range lattice {
			x, y := h.apply(float64(l.a), float64(l.b))
			fmt.Fprintf(os.Stderr, "  lattice (%d,%d) at (%.0f,%.0f) fit err %.1f\n", l.a, l.b, pts[i][0], pts[i][1], math.Hypot(x-pts[i][0], y-pts[i][1]))
		}
	}

	if square >= smallBoardMaxSquarePx {
		return nil, false
	}

	// All 7x7 inner corners found: the outer corners are one square past the
	// outermost lattice lines, no grid fit needed.
	if maxA-minA == 6 && maxB-minB == 6 && len(lattice) >= xCornerFullLattice {
		out := make([]image.Point, 4)
		for i, l := range [][2]int{{minA - 1, minB - 1}, {maxA + 1, minB - 1}, {maxA + 1, maxB + 1}, {minA - 1, maxB + 1}} {
			x, y := h.apply(float64(l[0]), float64(l[1]))
			out[i] = image.Point{X: int(math.Round(x)) + bounds.Min.X, Y: int(math.Round(y)) + bounds.Min.Y}
		}
		if debugFind {
			fmt.Fprintf(os.Stderr, "[small] full 7x7 lattice, corners %v\n", out)
		}
		return out, true
	}

	// Rectify: lattice coordinate (a, b) lands at pixel
	// ((a-ca+half)*S, (b-cb+half)*S) of the warped image.
	const s = float64(rectifiedSquarePx)
	const half = float64(rectifiedHalfSquares)
	n := 2 * rectifiedHalfSquares * rectifiedSquarePx
	warped := image.NewRGBA(image.Rect(0, 0, n, n))
	for wy := 0; wy < n; wy++ {
		b := (float64(wy)+0.5)/s - half + cb
		for wx := 0; wx < n; wx++ {
			a := (float64(wx)+0.5)/s - half + ca
			x, y := h.apply(a, b)
			if x < 0 || y < 0 || x > float64(width) || y > float64(height) {
				// Outside the camera image. A flat fill adds no grid-like
				// edges (clamping would smear border pixels into stripes).
				warped.SetRGBA(wx, wy, color.RGBA{128, 128, 128, 255})
				continue
			}
			warped.SetRGBA(wx, wy, sampleBilinear(img, x-0.5, y-0.5))
		}
	}

	if debugFind {
		_ = rimage.WriteImageToFile("/tmp/small_warped.png", warped)
	}
	wc, ok := findBoardGrid(warped, gridOptions{permissive: true, squarePx: s})
	if !ok {
		if debugFind {
			fmt.Fprintf(os.Stderr, "[small] no grid found in rectified image\n")
		}
		return nil, false
	}

	// The rectified board must come out roughly square, 8 rectified squares on a side.
	for i := range wc {
		nxt := wc[(i+1)%4]
		side := math.Hypot(float64(nxt.X-wc[i].X), float64(nxt.Y-wc[i].Y)) / s
		if side < 6.5 || side > 9.5 {
			if debugFind {
				fmt.Fprintf(os.Stderr, "[small] rejecting rectified corners %v (side %.2f squares)\n", wc, side)
			}
			return nil, false
		}
	}

	out := make([]image.Point, 4)
	for i, p := range wc {
		a := float64(p.X)/s - half + ca
		b := float64(p.Y)/s - half + cb
		x, y := h.apply(a, b)
		out[i] = image.Point{X: int(math.Round(x)) + bounds.Min.X, Y: int(math.Round(y)) + bounds.Min.Y}
	}
	if debugFind {
		fmt.Fprintf(os.Stderr, "[small] rectified corners %v -> %v\n", wc, out)
	}
	return out, true
}

// detectXCorners runs a ChESS-style detector (Bennett & Lasenby 2013): sample
// 16 points on a ring around each pixel. At a checkerboard X-corner, opposite
// samples match and samples a quarter turn apart differ.
func detectXCorners(gray [][]int, width, height int) []xCorner {
	r := float64(xCornerRadius)
	var off [16][2]int
	for k := range 16 {
		ang := float64(k) * 2 * math.Pi / 16
		off[k] = [2]int{int(math.Round(r * math.Cos(ang))), int(math.Round(r * math.Sin(ang)))}
	}

	pad := xCornerRadius + 1
	resp := make([][]float64, height)
	for y := range height {
		resp[y] = make([]float64, width)
	}
	for y := pad; y < height-pad; y++ {
		for x := pad; x < width-pad; x++ {
			var s [16]float64
			var ringSum float64
			for k := range 16 {
				s[k] = float64(gray[y+off[k][1]][x+off[k][0]])
				ringSum += s[k]
			}
			var sumResp, diffResp float64
			for k := range 4 {
				sumResp += math.Abs(s[k] + s[k+8] - s[k+4] - s[k+12])
			}
			for k := range 8 {
				diffResp += math.Abs(s[k] - s[k+8])
			}
			var local float64
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					local += float64(gray[y+dy][x+dx])
				}
			}
			meanResp := math.Abs(ringSum/16 - local/9)
			resp[y][x] = sumResp - diffResp - 16*meanResp
		}
	}

	// Non-maximum suppression over a (2r+1)^2 window.
	k := xCornerRadius
	var out []xCorner
	for y := pad; y < height-pad; y++ {
		for x := pad; x < width-pad; x++ {
			v := resp[y][x]
			if v < xCornerMinResponse {
				continue
			}
			isMax := true
			for dy := -k; dy <= k && isMax; dy++ {
				yy := y + dy
				if yy < 0 || yy >= height {
					continue
				}
				for dx := -k; dx <= k; dx++ {
					xx := x + dx
					if xx < 0 || xx >= width || (dx == 0 && dy == 0) {
						continue
					}
					if resp[yy][xx] > v || (resp[yy][xx] == v && (dy < 0 || (dy == 0 && dx < 0))) {
						isMax = false
						break
					}
				}
			}
			if isMax {
				out = append(out, xCorner{float64(x), float64(y), v})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].resp > out[j].resp })

	// The response scales with contrast, so on a dim board even real corners
	// are weak. Keep peaks within a fraction of the strong ones.
	if len(out) > 10 {
		cut := xCornerRelResponse * out[9].resp
		n := sort.Search(len(out), func(i int) bool { return out[i].resp < cut })
		out = out[:n]
	}
	return out
}

// growLattice finds the largest set of X-corners that sit on one
// (projectively distorted) square grid, and assigns each its integer grid
// coordinate. Axis a runs roughly along +x, axis b roughly along +y, so the
// lattice keeps the image's orientation. It returns parallel slices.
func growLattice(corners []xCorner) ([]latticeIdx, [][2]float64) {
	var bestIdx []latticeIdx
	var bestPts [][2]float64

	tries := 0
	for seed := range corners {
		if tries >= 15 || len(bestIdx) >= 30 {
			break
		}
		u, v, ok := seedAxes(corners, seed)
		if !ok {
			continue
		}
		tries++

		assigned := map[latticeIdx]int{{0, 0}: seed}
		used := map[int]bool{seed: true}
		o := corners[seed]

		for changed := true; changed; {
			changed = false

			idxs := make([]latticeIdx, 0, len(assigned))
			pts := make([][2]float64, 0, len(assigned))
			for k, c := range assigned {
				idxs = append(idxs, k)
				pts = append(pts, [2]float64{corners[c].x, corners[c].y})
			}
			var h homography
			useH := false
			if len(assigned) >= 6 {
				h, useH = fitHomography(idxs, pts)
			}
			predict := func(a, b int) (float64, float64) {
				if useH {
					return h.apply(float64(a), float64(b))
				}
				return o.x + float64(a)*u[0] + float64(b)*v[0], o.y + float64(a)*u[1] + float64(b)*v[1]
			}

			minA, maxA, minB, maxB := 0, 0, 0, 0
			for k := range assigned {
				minA, maxA = min(minA, k.a), max(maxA, k.a)
				minB, maxB = min(minB, k.b), max(maxB, k.b)
			}
			for a := minA - 1; a <= maxA+1; a++ {
				for b := minB - 1; b <= maxB+1; b++ {
					key := latticeIdx{a, b}
					if _, ok := assigned[key]; ok {
						continue
					}
					_, n1 := assigned[latticeIdx{a + 1, b}]
					_, n2 := assigned[latticeIdx{a - 1, b}]
					_, n3 := assigned[latticeIdx{a, b + 1}]
					_, n4 := assigned[latticeIdx{a, b - 1}]
					if !n1 && !n2 && !n3 && !n4 {
						continue
					}
					px, py := predict(a, b)
					qx, qy := predict(a+1, b)
					rx, ry := predict(a, b+1)
					step := math.Min(math.Hypot(qx-px, qy-py), math.Hypot(rx-px, ry-py))
					// Of the unused corners close to the prediction, take the
					// strongest: a weak response next to a piece is more likely
					// noise than the grid corner. (corners is sorted by response.)
					best := -1
					for ci, c := range corners {
						if !used[ci] && math.Hypot(c.x-px, c.y-py) < latticeSnap*step {
							best = ci
							break
						}
					}
					if best >= 0 {
						assigned[key] = best
						used[best] = true
						changed = true
					}
				}
			}
		}

		if len(assigned) > len(bestIdx) {
			bestIdx = bestIdx[:0]
			bestPts = bestPts[:0]
			for k, c := range assigned {
				bestIdx = append(bestIdx, k)
				bestPts = append(bestPts, [2]float64{corners[c].x, corners[c].y})
			}
		}
	}
	return bestIdx, bestPts
}

// seedAxes picks the two lattice step vectors at a seed corner from its
// nearest neighbours: u is the most horizontal (pointing +x), v the most
// vertical (pointing +y), of similar length and roughly perpendicular.
func seedAxes(corners []xCorner, seed int) ([2]float64, [2]float64, bool) {
	s := corners[seed]
	type nb struct {
		dx, dy, d float64
	}
	var nbs []nb
	for i, c := range corners {
		if i == seed {
			continue
		}
		dx, dy := c.x-s.x, c.y-s.y
		nbs = append(nbs, nb{dx, dy, math.Hypot(dx, dy)})
	}
	if len(nbs) < 2 {
		return [2]float64{}, [2]float64{}, false
	}
	sort.Slice(nbs, func(i, j int) bool { return nbs[i].d < nbs[j].d })
	if len(nbs) > 6 {
		nbs = nbs[:6]
	}
	near := nbs[0].d
	if near < 4 {
		return [2]float64{}, [2]float64{}, false
	}

	var u, v [2]float64
	haveU, haveV := false, false
	for _, n := range nbs {
		if n.d > 1.6*near {
			continue
		}
		if math.Abs(n.dx) >= math.Abs(n.dy) {
			if !haveU {
				u = [2]float64{n.dx, n.dy}
				if u[0] < 0 {
					u = [2]float64{-u[0], -u[1]}
				}
				haveU = true
			}
		} else if !haveV {
			v = [2]float64{n.dx, n.dy}
			if v[1] < 0 {
				v = [2]float64{-v[0], -v[1]}
			}
			haveV = true
		}
	}
	if !haveU || !haveV {
		return u, v, false
	}
	lu, lv := math.Hypot(u[0], u[1]), math.Hypot(v[0], v[1])
	if lu/lv < 0.6 || lu/lv > 1.6 {
		return u, v, false
	}
	if math.Abs(u[0]*v[0]+u[1]*v[1])/(lu*lv) > 0.5 {
		return u, v, false
	}
	return u, v, true
}

// fitHomography fits (a, b) -> (x, y) by linear least squares with h33 = 1.
// Pixel coordinates are normalised first for conditioning.
func fitHomography(idx []latticeIdx, pts [][2]float64) (homography, bool) {
	if len(idx) < 4 {
		return homography{}, false
	}
	var mx, my float64
	for _, p := range pts {
		mx += p[0]
		my += p[1]
	}
	mx /= float64(len(pts))
	my /= float64(len(pts))
	var sc float64
	for _, p := range pts {
		sc += math.Hypot(p[0]-mx, p[1]-my)
	}
	sc /= float64(len(pts))
	if sc < 1e-9 {
		return homography{}, false
	}

	// Normal equations for the 8 unknowns.
	var ata [8][8]float64
	var atb [8]float64
	add := func(row [8]float64, rhs float64) {
		for i := range 8 {
			for j := range 8 {
				ata[i][j] += row[i] * row[j]
			}
			atb[i] += row[i] * rhs
		}
	}
	for i, l := range idx {
		a, b := float64(l.a), float64(l.b)
		x, y := (pts[i][0]-mx)/sc, (pts[i][1]-my)/sc
		add([8]float64{a, b, 1, 0, 0, 0, -x * a, -x * b}, x)
		add([8]float64{0, 0, 0, a, b, 1, -y * a, -y * b}, y)
	}
	sol, ok := solve8(ata, atb)
	if !ok {
		return homography{}, false
	}
	// Undo the normalisation: x = sc*x' + mx.
	hn := [9]float64{sol[0], sol[1], sol[2], sol[3], sol[4], sol[5], sol[6], sol[7], 1}
	var h homography
	for j := range 3 {
		h[j] = sc*hn[j] + mx*hn[6+j]
		h[3+j] = sc*hn[3+j] + my*hn[6+j]
		h[6+j] = hn[6+j]
	}
	return h, true
}

func solve8(a [8][8]float64, b [8]float64) ([8]float64, bool) {
	const n = 8
	for col := range n {
		piv := col
		for r := col + 1; r < n; r++ {
			if math.Abs(a[r][col]) > math.Abs(a[piv][col]) {
				piv = r
			}
		}
		if math.Abs(a[piv][col]) < 1e-12 {
			return b, false
		}
		a[col], a[piv] = a[piv], a[col]
		b[col], b[piv] = b[piv], b[col]
		for r := col + 1; r < n; r++ {
			f := a[r][col] / a[col][col]
			for c := col; c < n; c++ {
				a[r][c] -= f * a[col][c]
			}
			b[r] -= f * b[col]
		}
	}
	var x [8]float64
	for r := n - 1; r >= 0; r-- {
		s := b[r]
		for c := r + 1; c < n; c++ {
			s -= a[r][c] * x[c]
		}
		x[r] = s / a[r][r]
	}
	return x, true
}

func sampleBilinear(img image.Image, x, y float64) color.RGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	x = math.Max(0, math.Min(float64(w-1), x))
	y = math.Max(0, math.Min(float64(h-1), y))
	x0, y0 := int(x), int(y)
	x1, y1 := min(x0+1, w-1), min(y0+1, h-1)
	fx, fy := x-float64(x0), y-float64(y0)

	at := func(px, py int) [3]float64 {
		r, g, bb, _ := img.At(b.Min.X+px, b.Min.Y+py).RGBA()
		return [3]float64{float64(r >> 8), float64(g >> 8), float64(bb >> 8)}
	}
	c00, c10, c01, c11 := at(x0, y0), at(x1, y0), at(x0, y1), at(x1, y1)
	var out [3]uint8
	for i := range 3 {
		v := c00[i]*(1-fx)*(1-fy) + c10[i]*fx*(1-fy) + c01[i]*(1-fx)*fy + c11[i]*fx*fy
		out[i] = uint8(math.Round(v))
	}
	return color.RGBA{out[0], out[1], out[2], 255}
}

func latticeSpan(lattice []latticeIdx) (minA, maxA, minB, maxB int) {
	minA, maxA, minB, maxB = math.MaxInt, math.MinInt, math.MaxInt, math.MinInt
	for _, l := range lattice {
		minA, maxA = min(minA, l.a), max(maxA, l.a)
		minB, maxB = min(minB, l.b), max(maxB, l.b)
	}
	return
}

// trimLatticeSpan drops the end row or column with fewer points while a span
// is wider than the 7 inner lines of a chessboard.
func trimLatticeSpan(lattice []latticeIdx, pts [][2]float64) ([]latticeIdx, [][2]float64) {
	minA, maxA, minB, maxB := latticeSpan(lattice)
	count := func(f func(latticeIdx) bool) int {
		n := 0
		for _, l := range lattice {
			if f(l) {
				n++
			}
		}
		return n
	}
	var drop func(latticeIdx) bool
	switch {
	case maxA-minA > 6:
		if count(func(l latticeIdx) bool { return l.a == minA }) < count(func(l latticeIdx) bool { return l.a == maxA }) {
			drop = func(l latticeIdx) bool { return l.a == minA }
		} else {
			drop = func(l latticeIdx) bool { return l.a == maxA }
		}
	case maxB-minB > 6:
		if count(func(l latticeIdx) bool { return l.b == minB }) < count(func(l latticeIdx) bool { return l.b == maxB }) {
			drop = func(l latticeIdx) bool { return l.b == minB }
		} else {
			drop = func(l latticeIdx) bool { return l.b == maxB }
		}
	default:
		return lattice, pts
	}
	var outL []latticeIdx
	var outP [][2]float64
	for i, l := range lattice {
		if !drop(l) {
			outL = append(outL, l)
			outP = append(outP, pts[i])
		}
	}
	return outL, outP
}
