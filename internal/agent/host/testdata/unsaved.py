# A GTK 4 program with unsaved text. Closing its window asks "Save changes?" in
# a dialog window (Gtk.AlertDialog: a transient, modal toplevel). A second
# window, "Find", is a child of the first that does not block it.
import sys
import gi
gi.require_version("Gtk", "4.0")
from gi.repository import Gtk

app = Gtk.Application(application_id="test.Unsaved")


def on_close(win):
    dlg = Gtk.AlertDialog()
    dlg.set_message("Save changes?")
    dlg.set_detail("There is unsaved text.")
    dlg.set_buttons(["Cancel", "Discard"])
    dlg.set_cancel_button(0)
    dlg.set_default_button(0)

    def done(d, res):
        try:
            if d.choose_finish(res) == 1:
                win.destroy()
        except Exception:
            pass
    dlg.choose(win, None, done)
    return True


def activate(a):
    global win
    win = Gtk.ApplicationWindow(application=a, title="Unsaved text")
    win.set_default_size(500, 300)
    tv = Gtk.TextView()
    tv.get_buffer().set_text("some unsaved text")
    win.set_child(tv)
    win.connect("close-request", on_close)
    win.present()
    if "--find" in sys.argv:
        find = Gtk.Window(title="Find", transient_for=win, modal=False)
        find.set_default_size(300, 80)
        find.set_child(Gtk.Entry())
        find.present()


app.connect("activate", activate)
app.run([sys.argv[0]])
