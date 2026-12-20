describe("The whole chain, the web terminal and the other tabs of a machine: the terminal stays alive while another tab of the same machine is shown. A shell variable set in the terminal is still there after a visit to the Screen tab and back, it is the same shell (same process), and the terminal's size is unchanged.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "desk", "guest_file")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)

p = browser_open(path = "/environments/%s/machines/m/terminal" % e)
page_expect(p, text = "Connected", timeout = 60)

# State that lives only in this shell: a variable, its process and its size.
page_type(p, "KEPT=still-here-$((6*7)); echo $$ > /tmp/shell-pid-1; stty size > /tmp/size-1; echo $KEPT > /tmp/kept-1\n")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/kept-1"), "still-here-42", "the shell ran the line"), timeout = 30, every = 0.5)

# Another tab of the same machine, and back.
page_click(p, role = "tab", name = "Screen")
retry(lambda: assert_true("/screen" in page_url(p), "the Screen tab is shown: " + page_url(p)), timeout = 10, every = 0.5)
page_click(p, role = "tab", name = "Terminal")
retry(lambda: assert_true(page_url(p).endswith("/terminal"), "the Terminal tab is shown: " + page_url(p)), timeout = 10, every = 0.5)
page_expect(p, text = "Connected", timeout = 60)
page_picture(p, "1-back-in-the-terminal")

page_type(p, "echo $KEPT > /tmp/kept-2; echo $$ > /tmp/shell-pid-2; stty size > /tmp/size-2\n")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/kept-2"), "still-here-42", "the variable is still there: the terminal kept its shell"), timeout = 30, every = 0.5)
assert_eq(guest_file(e, "m", "/tmp/shell-pid-2"), guest_file(e, "m", "/tmp/shell-pid-1"), "the same shell, not a new one")
assert_eq(guest_file(e, "m", "/tmp/size-2"), guest_file(e, "m", "/tmp/size-1"), "the terminal's size did not change")
page_close(p)
