package compositor

// Rect is a half-open pixel rectangle.
type Rect struct{ X0, Y0, X1, Y1 int }

func (r Rect) W() int      { return r.X1 - r.X0 }
func (r Rect) H() int      { return r.Y1 - r.Y0 }
func (r Rect) Empty() bool { return r.X1 <= r.X0 || r.Y1 <= r.Y0 }
func (r Rect) Area() int {
	if r.Empty() {
		return 0
	}
	return r.W() * r.H()
}
func (r Rect) Add(x, y int) Rect { return Rect{r.X0 + x, r.Y0 + y, r.X1 + x, r.Y1 + y} }
func (r Rect) Contains(x, y int) bool {
	return x >= r.X0 && x < r.X1 && y >= r.Y0 && y < r.Y1
}
func (r Rect) Intersect(o Rect) Rect {
	if o.X0 > r.X0 {
		r.X0 = o.X0
	}
	if o.Y0 > r.Y0 {
		r.Y0 = o.Y0
	}
	if o.X1 < r.X1 {
		r.X1 = o.X1
	}
	if o.Y1 < r.Y1 {
		r.Y1 = o.Y1
	}
	if r.Empty() {
		return Rect{}
	}
	return r
}
func (r Rect) Union(o Rect) Rect {
	if r.Empty() {
		return o
	}
	if o.Empty() {
		return r
	}
	return Rect{min(r.X0, o.X0), min(r.Y0, o.Y0), max(r.X1, o.X1), max(r.Y1, o.Y1)}
}
func xywh(x, y, w, h int) Rect { return Rect{x, y, x + w, y + h} }

// Region is a set of rectangles (wl_region). It is capped to bound memory.
type Region struct{ Rects []Rect }

const maxRegionRects = 128

func (g *Region) Add(r Rect) {
	if r.Empty() {
		return
	}
	g.Rects = append(g.Rects, r)
	if len(g.Rects) > maxRegionRects {
		var u Rect
		for _, q := range g.Rects {
			u = u.Union(q)
		}
		g.Rects = []Rect{u}
	}
}

func (g *Region) Subtract(s Rect) {
	if s.Empty() {
		return
	}
	var out []Rect
	for _, r := range g.Rects {
		i := r.Intersect(s)
		if i.Empty() {
			out = append(out, r)
			continue
		}
		if r.Y0 < i.Y0 {
			out = append(out, Rect{r.X0, r.Y0, r.X1, i.Y0})
		}
		if i.Y1 < r.Y1 {
			out = append(out, Rect{r.X0, i.Y1, r.X1, r.Y1})
		}
		if r.X0 < i.X0 {
			out = append(out, Rect{r.X0, i.Y0, i.X0, i.Y1})
		}
		if i.X1 < r.X1 {
			out = append(out, Rect{i.X1, i.Y0, r.X1, i.Y1})
		}
	}
	g.Rects = out
	if len(g.Rects) > maxRegionRects {
		var u Rect
		for _, q := range g.Rects {
			u = u.Union(q)
		}
		g.Rects = []Rect{u}
	}
}

func (g *Region) Contains(x, y int) bool {
	for _, r := range g.Rects {
		if r.Contains(x, y) {
			return true
		}
	}
	return false
}

func (g *Region) Clone() *Region {
	if g == nil {
		return nil
	}
	return &Region{Rects: append([]Rect(nil), g.Rects...)}
}

// Damage accumulates screen rectangles. Past maxDamageRects it collapses to
// the bounding box, so work per frame stays bounded.
type Damage struct{ Rects []Rect }

const maxDamageRects = 16

func (d *Damage) Add(r Rect) {
	if r.Empty() {
		return
	}
	for i, q := range d.Rects {
		if q.Intersect(r).Area()*2 >= min(q.Area(), r.Area()) { // overlap a lot: merge
			d.Rects[i] = q.Union(r)
			d.compact(i)
			return
		}
	}
	d.Rects = append(d.Rects, r)
	if len(d.Rects) > maxDamageRects {
		var u Rect
		for _, q := range d.Rects {
			u = u.Union(q)
		}
		d.Rects = []Rect{u}
	}
}

// compact merges rect i with others it now overlaps.
func (d *Damage) compact(i int) {
	for j := 0; j < len(d.Rects); j++ {
		if j != i && d.Rects[j].Intersect(d.Rects[i]).Area() > 0 {
			d.Rects[i] = d.Rects[i].Union(d.Rects[j])
			d.Rects = append(d.Rects[:j], d.Rects[j+1:]...)
			if j < i {
				i--
			}
			j = -1
		}
	}
}

func (d *Damage) Empty() bool { return len(d.Rects) == 0 }
func (d *Damage) Clear()      { d.Rects = d.Rects[:0] }
