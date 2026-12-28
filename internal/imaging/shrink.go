package imaging

import (
	"image"
	"math"

	"golang.org/x/image/draw"
)

// blend is how a row or column of a smaller picture comes from those of the
// larger one: from first on, each with its weight.
type blend struct {
	first   int
	weights []float32
}

// blends makes to rows or columns out of from (Catmull-Rom, widened so that
// every pixel of the larger picture counts).
func blends(to, from int) []blend {
	scale := float64(from) / float64(to)
	wide := max(scale, 1)
	reach := draw.CatmullRom.Support * wide
	out := make([]blend, to)
	for i := range out {
		center := float64((float64(i)+0.5)*scale) - 0.5
		first, end := max(0, int(math.Ceil(center-reach))), min(from, int(math.Floor(center+reach))+1)
		weights := make([]float64, end-first)
		sum := 0.0
		for j := range weights {
			if t := math.Abs(float64(first+j)-center) / wide; t < draw.CatmullRom.Support {
				weights[j] = draw.CatmullRom.At(t)
				sum += weights[j]
			}
		}
		out[i] = blend{first, make([]float32, len(weights))}
		for j, w := range weights {
			out[i].weights[j] = float32(w / sum)
		}
	}
	return out
}

// shrink scales img down to w x h pixels. The result is that of
// golang.org/x/image/draw's CatmullRom, which keeps 32 bytes for each pixel of
// w times the height of img: half a gigabyte for a large photo. This keeps the
// few rows it works on. Like there, products are converted (to float32) before
// they are added: otherwise some processors round differently, and the same
// book would not give the same file everywhere.
func shrink(img image.Image, w, h int) *image.RGBA {
	b := img.Bounds()
	columns, rows := blends(w, b.Dx()), blends(h, b.Dy())
	most := 0
	for _, r := range rows {
		most = max(most, len(r.weights))
	}
	kept := make([][]float32, most) // the rows of img at the new width, by number
	for i := range kept {
		kept[i] = make([]float32, 4*w)
	}
	line := image.NewRGBA(image.Rect(0, 0, b.Dx(), 1))
	next := 0 // the first row that was not read yet
	sum := make([]float32, 4*w)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y, r := range rows {
		for next = max(next, r.first); next < r.first+len(r.weights); next++ {
			draw.Draw(line, line.Bounds(), img, image.Pt(b.Min.X, b.Min.Y+next), draw.Src)
			narrow(kept[next%most], line.Pix, columns)
		}
		clear(sum)
		for i, weight := range r.weights {
			for x, v := range kept[(r.first+i)%most] {
				sum[x] += float32(weight * v)
			}
		}
		out := dst.Pix[y*dst.Stride:]
		for x := 0; x < len(sum); x += 4 {
			// Next to a hard edge a color can go beyond its limits: the largest
			// is the opacity, as colors in RGBA pictures are multiplied by it.
			a := min(max(sum[x+3], 0), 255)
			for c := range 3 {
				out[x+c] = uint8(min(max(sum[x+c], 0), a) + 0.5)
			}
			out[x+3] = uint8(a + 0.5)
		}
	}
	return dst
}

// narrow makes one row of pixels as wide as there are columns.
func narrow(out []float32, row []uint8, columns []blend) {
	for x, c := range columns {
		var r, g, b, a float32
		px := row[4*c.first:]
		for i, weight := range c.weights {
			p := px[4*i : 4*i+4 : 4*i+4]
			r += float32(weight * float32(p[0]))
			g += float32(weight * float32(p[1]))
			b += float32(weight * float32(p[2]))
			a += float32(weight * float32(p[3]))
		}
		out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = r, g, b, a
	}
}
