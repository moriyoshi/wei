package compositor

// Built-in cursor images, drawn from small bitmaps at start-up. They are used
// for cursor-shape requests and for the window frame. Pixels are 0xAARRGGBB.

import "sync"

// cursorCache is shared by all compositors of the process. The cursors in it
// are never changed after they are built.
var (
	cursorMu    sync.Mutex
	cursorCache = map[uint32]*Cursor{}
)

const (
	cB = 0xff000000
	cW = 0xffffffff
)

func builtinCursor(shape uint32) *Cursor {
	cursorMu.Lock()
	defer cursorMu.Unlock()
	if c, ok := cursorCache[shape]; ok {
		return c
	}
	var c *Cursor
	switch shape {
	case 9, 10: // text
		c = bitmapCursor(ibeam, 4, 8)
	case 4, 16, 17: // pointer, grab
		c = bitmapCursor(hand, 5, 1)
	case 8, 7: // crosshair, cell
		c = bitmapCursor(cross, 7, 7)
	case 18, 25, 26, 30: // horizontal resize
		c = bitmapCursor(hresize, 7, 4)
	case 19, 22, 27, 31:
		c = bitmapCursor(vresize, 4, 7)
	case 21, 23, 29:
		c = bitmapCursor(nwse, 6, 6)
	case 20, 24, 28:
		c = bitmapCursor(nesw, 6, 6)
	case 13, 32:
		c = bitmapCursor(moveCur, 7, 7)
	case 6, 5:
		c = bitmapCursor(waitCur, 5, 5)
	case 15, 14:
		c = bitmapCursor(noCur, 6, 6)
	default:
		c = bitmapCursor(arrow, 0, 0)
	}
	cursorCache[shape] = c
	return c
}

// bitmapCursor builds a cursor from rows of text: '#' black, '.' white, ' ' clear.
func bitmapCursor(rows []string, hx, hy int) *Cursor {
	h := len(rows)
	w := 0
	for _, r := range rows {
		w = max(w, len(r))
	}
	c := &Cursor{W: w, H: h, HotX: hx, HotY: hy, Pix: make([]uint32, w*h)}
	for y, r := range rows {
		for x := 0; x < len(r); x++ {
			switch r[x] {
			case '#':
				c.Pix[y*w+x] = cB
			case '.':
				c.Pix[y*w+x] = cW
			}
		}
	}
	return c
}

var arrow = []string{
	"#",
	"##",
	"#.#",
	"#..#",
	"#...#",
	"#....#",
	"#.....#",
	"#......#",
	"#.......#",
	"#........#",
	"#.....#####",
	"#..#..#",
	"#.# #..#",
	"##  #..#",
	"#    #..#",
	"     #..#",
	"      ##",
}

var ibeam = []string{
	"##.##",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"  #  ",
	"##.##",
}

var hand = []string{
	"    ##",
	"   #..#",
	"   #..#",
	"   #..#",
	"   #..###",
	"   #..#..###",
	" ###..#..#..#",
	"#..#..#..#..#",
	"#..#........#",
	"#...........#",
	" #..........#",
	" #..........#",
	"  #........#",
	"  #........#",
	"   #......#",
	"   #......#",
	"   ########",
}

var cross = []string{
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
	"             ",
	"######   ####",
	"             ",
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
	"      #      ",
}

var hresize = []string{
	"   #       #   ",
	"  ##       ##  ",
	" ##         ## ",
	"###############",
	" ##         ## ",
	"  ##       ##  ",
	"   #       #   ",
}

var vresize = []string{
	"    #    ",
	"   ###   ",
	"  #####  ",
	" ####### ",
	"    #    ",
	"    #    ",
	"    #    ",
	"    #    ",
	"    #    ",
	"    #    ",
	" ####### ",
	"  #####  ",
	"   ###   ",
	"    #    ",
}

var nwse = []string{
	"#####    ",
	"####     ",
	"###      ",
	"# ##     ",
	"#  ##    ",
	"    ##   ",
	"     ## #",
	"      ###",
	"     ####",
	"    #####",
}

var nesw = []string{
	"    #####",
	"     ####",
	"      ###",
	"     ## #",
	"    ##  #",
	"   ##    ",
	"# ##     ",
	"###      ",
	"####     ",
	"#####    ",
}

var moveCur = []string{
	"       #       ",
	"      ###      ",
	"     #####     ",
	"       #       ",
	"   #   #   #   ",
	"  ##   #   ##  ",
	" ############# ",
	"  ##   #   ##  ",
	"   #   #   #   ",
	"       #       ",
	"     #####     ",
	"      ###      ",
	"       #       ",
}

var waitCur = []string{
	" ######## ",
	"  #....#  ",
	"   #..#   ",
	"    ##    ",
	"    ##    ",
	"   #..#   ",
	"  #....#  ",
	" ######## ",
}

var noCur = []string{
	"   #####   ",
	" ##     ## ",
	" #  #   #  ",
	"#    #   # ",
	"#     #  # ",
	"#      # # ",
	" #      ## ",
	" ##     ## ",
	"   #####   ",
}
