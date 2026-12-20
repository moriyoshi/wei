#!/usr/bin/env python3
"""Runs inside the container made by gen.sh. Compiles every layout and variant
that xkeyboard-config lists in rules/evdev.xml and rules/evdev.extras.xml with
libxkbcommon, and writes next to the text the table libxkbcommon itself gives for
it (keysym and modifiers of every key, level and group, and what every
modifier-like key does to the state). Output: /out (index.json, xkb/N.xkb,
tables/N.json, keysyms.json).

The tables are the oracle of the Go tests: nothing here is read at run time."""
import ctypes, hashlib, json, os, subprocess, sys
import xml.etree.ElementTree as ET

RULES = "/usr/share/X11/xkb/rules"
OUT = sys.argv[1] if len(sys.argv) > 1 else "/out"

xkb = ctypes.CDLL("libxkbcommon.so.0")
c_u32, c_p, c_cp = ctypes.c_uint32, ctypes.c_void_p, ctypes.c_char_p


class Names(ctypes.Structure):
    _fields_ = [("rules", c_cp), ("model", c_cp), ("layout", c_cp), ("variant", c_cp), ("options", c_cp)]


xkb.xkb_context_new.restype = c_p
xkb.xkb_context_new.argtypes = [c_u32]
xkb.xkb_keymap_new_from_names.restype = c_p
xkb.xkb_keymap_new_from_names.argtypes = [c_p, ctypes.POINTER(Names), c_u32]
xkb.xkb_keymap_new_from_string.restype = c_p
xkb.xkb_keymap_new_from_string.argtypes = [c_p, c_cp, c_u32, c_u32]
xkb.xkb_keymap_min_keycode.restype = c_u32
xkb.xkb_keymap_min_keycode.argtypes = [c_p]
xkb.xkb_keymap_max_keycode.restype = c_u32
xkb.xkb_keymap_max_keycode.argtypes = [c_p]
xkb.xkb_keymap_num_layouts_for_key.restype = c_u32
xkb.xkb_keymap_num_layouts_for_key.argtypes = [c_p, c_u32]
xkb.xkb_keymap_num_levels_for_key.restype = c_u32
xkb.xkb_keymap_num_levels_for_key.argtypes = [c_p, c_u32, c_u32]
xkb.xkb_keymap_key_get_syms_by_level.restype = ctypes.c_int
xkb.xkb_keymap_key_get_syms_by_level.argtypes = [c_p, c_u32, c_u32, c_u32, ctypes.POINTER(ctypes.POINTER(c_u32))]
xkb.xkb_keymap_key_get_mods_for_level.restype = ctypes.c_size_t
xkb.xkb_keymap_key_get_mods_for_level.argtypes = [c_p, c_u32, c_u32, c_u32, ctypes.POINTER(c_u32), ctypes.c_size_t]
xkb.xkb_keymap_num_layouts.restype = c_u32
xkb.xkb_keymap_num_layouts.argtypes = [c_p]
xkb.xkb_state_new.restype = c_p
xkb.xkb_state_new.argtypes = [c_p]
xkb.xkb_state_unref.argtypes = [c_p]
xkb.xkb_keymap_unref.argtypes = [c_p]
xkb.xkb_state_update_key.restype = c_u32
xkb.xkb_state_update_key.argtypes = [c_p, c_u32, c_u32]
xkb.xkb_state_serialize_mods.restype = c_u32
xkb.xkb_state_serialize_mods.argtypes = [c_p, c_u32]
xkb.xkb_state_serialize_layout.restype = c_u32
xkb.xkb_state_serialize_layout.argtypes = [c_p, c_u32]
xkb.xkb_state_update_mask.restype = c_u32
xkb.xkb_state_update_mask.argtypes = [c_p, c_u32, c_u32, c_u32, c_u32, c_u32, c_u32]
xkb.xkb_state_key_get_one_sym.restype = c_u32
xkb.xkb_state_key_get_one_sym.argtypes = [c_p, c_u32]
xkb.xkb_keysym_to_utf32.restype = c_u32
xkb.xkb_keysym_to_utf32.argtypes = [c_u32]
xkb.xkb_keysym_get_name.restype = ctypes.c_int
xkb.xkb_keysym_get_name.argtypes = [c_u32, ctypes.c_char_p, ctypes.c_size_t]

CTX = xkb.xkb_context_new(0)
DEP, LAT, LOCK = 1, 2, 4


def names_of(layout, variant):
    return Names(b"evdev", b"pc105", layout.encode(), variant.encode(), b"")


def keymap_for(layout, variant):
    return xkb.xkb_keymap_new_from_names(CTX, ctypes.byref(names_of(layout, variant)), 0)


def compile_text(layout, variant):
    cmd = ["xkbcli", "compile-keymap", "--rules", "evdev", "--model", "pc105", "--layout", layout]
    if variant:
        cmd += ["--variant", variant]
    r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode != 0 or not r.stdout.startswith("xkb_keymap"):
        return None, r.stderr.strip()[-300:]
    return r.stdout, ""


def keysym_name(s):
    b = ctypes.create_string_buffer(64)
    xkb.xkb_keysym_get_name(s, b, 64)
    return b.value.decode()


def table(km):
    """Every (evdev key, group, level) with its keysym and the smallest modifier mask producing the level."""
    rows = []
    ngroups = xkb.xkb_keymap_num_layouts(km)
    for kc in range(xkb.xkb_keymap_min_keycode(km), xkb.xkb_keymap_max_keycode(km) + 1):
        if kc < 9 or kc - 8 > 247:
            continue
        for g in range(xkb.xkb_keymap_num_layouts_for_key(km, kc)):
            for lv in range(xkb.xkb_keymap_num_levels_for_key(km, kc, g)):
                p = ctypes.POINTER(c_u32)()
                n = xkb.xkb_keymap_key_get_syms_by_level(km, kc, g, lv, ctypes.byref(p))
                if n < 1 or p[0] == 0:
                    continue
                masks = (c_u32 * 8)()
                nm = xkb.xkb_keymap_key_get_mods_for_level(km, kc, g, lv, masks, 8)
                ms = sorted(masks[:nm], key=lambda m: (bin(m).count("1"), m)) or [0]
                rows.append([kc - 8, g, lv, p[0], ms[0], len(ms) > 1 and ms[1] or -1, n])
    return ngroups, rows


def snap(st):
    return [xkb.xkb_state_serialize_mods(st, DEP), xkb.xkb_state_serialize_mods(st, LAT), xkb.xkb_state_serialize_mods(st, LOCK),
            xkb.xkb_state_serialize_layout(st, DEP), xkb.xkb_state_serialize_layout(st, LAT), xkb.xkb_state_serialize_layout(st, LOCK)]


def effects(km, rows):
    """For each key that changes the modifier or group state when pressed from the neutral state: what it does."""
    fx = []
    for kc in sorted({r[0] for r in rows}):
        st = xkb.xkb_state_new(km)
        base = snap(st)
        xkb.xkb_state_update_key(st, kc + 8, 1)
        down = snap(st)
        xkb.xkb_state_update_key(st, kc + 8, 0)
        up = snap(st)
        xkb.xkb_state_update_key(st, kc + 8, 1)
        down2 = snap(st)
        xkb.xkb_state_update_key(st, kc + 8, 0)
        up2 = snap(st)
        xkb.xkb_state_unref(st)
        if down == base and up == base:
            continue
        fx.append({"key": kc, "base": base, "down": down, "up": up, "down2": down2, "up2": up2})
    return fx


def compact_fx(fx):
    """Per key: mods (depressed, latched, locked) after press, release, press, release; the group fields must all be zero."""
    out = []
    for f in fx:
        flat = []
        for k in ("base", "down", "up", "down2", "up2"):
            if any(f[k][3:]):
                raise SystemExit("a key changes the group: not supported yet (key %d)" % f["key"])
            flat += f[k][:3]
        out.append([f["key"]] + flat)
    return out


def golden(rows):
    h = hashlib.sha256()
    for r in rows:
        h.update(("%d,%d,%d,%d,%d;" % tuple(r[:5])).encode())
    return h.hexdigest()


def check_rows(km, rows):
    """libxkbcommon itself must give the row's keysym for its mask and group: the table is what a client will compute."""
    bad = []
    st = xkb.xkb_state_new(km)
    for r in rows:
        xkb.xkb_state_update_mask(st, r[4], 0, 0, 0, 0, r[1])
        if xkb.xkb_state_key_get_one_sym(st, r[0] + 8) != r[3]:
            bad.append(r[:5])
    xkb.xkb_state_unref(st)
    return bad


def items(path):
    out = []
    root = ET.parse(path).getroot()
    for lay in root.iter("layout"):
        ci = lay.find("configItem")
        name = ci.findtext("name")
        desc = ci.findtext("description")
        short = ci.findtext("shortDescription") or ""
        lang = [e.text for e in ci.findall("languageList/iso639Id")]
        ctry = [e.text for e in ci.findall("countryList/iso3166Id")]
        out.append({"layout": name, "variant": "", "desc": desc, "short": short, "langs": lang, "countries": ctry})
        for v in lay.findall("variantList/variant"):
            vi = v.find("configItem")
            vlang = [e.text for e in vi.findall("languageList/iso639Id")] or lang
            vctry = [e.text for e in vi.findall("countryList/iso3166Id")] or ctry
            out.append({"layout": name, "variant": vi.findtext("name"), "desc": vi.findtext("description"),
                        "short": vi.findtext("shortDescription") or short, "langs": vlang, "countries": vctry})
    return out


def has_latin(rows):
    """Does group 1 type the Latin alphabet (the letters a-z at some level)?"""
    letters = set()
    for r in rows:
        if r[1] == 0 and (0x61 <= r[3] <= 0x7a):
            letters.add(r[3])
    return len(letters) >= 20


def main():
    os.makedirs(OUT + "/xkb", exist_ok=True)
    os.makedirs(OUT + "/tables", exist_ok=True)
    seen, index, failed, problems = set(), [], [], []
    keysyms = {}
    for src in ("evdev.xml", "evdev.extras.xml"):
        for it in items(RULES + "/" + src):
            idn = it["layout"] + ("(" + it["variant"] + ")" if it["variant"] else "")
            if idn in seen:
                continue
            seen.add(idn)
            it["id"] = idn
            it["source"] = src
            km1 = keymap_for(it["layout"], it["variant"])
            if not km1:
                failed.append([idn, "libxkbcommon refused it"])
                continue
            _, rows1 = table(km1)
            latin = has_latin(rows1)
            xkb.xkb_keymap_unref(km1)
            layout, variant = it["layout"], it["variant"]
            if not latin:
                layout, variant = layout + ",us", variant + ","
            text, err = compile_text(layout, variant)
            if text is None:
                failed.append([idn, err])
                continue
            km = keymap_for(layout, variant)
            ngroups, rows = table(km)
            fx = effects(km, rows)
            bad = check_rows(km, rows)
            xkb.xkb_keymap_unref(km)
            if bad:
                # keys libxkbcommon doesn't type with any one mask (the keypad of two braille layouts): left out
                problems.append([idn, bad[:10], len(bad)])
                rows = [r for r in rows if r[:5] not in bad]
            n = len(index)
            for r in rows:
                if r[3] not in keysyms:
                    keysyms[r[3]] = [xkb.xkb_keysym_to_utf32(r[3]), keysym_name(r[3])]
            it.update({"n": n, "groups": ngroups, "latin2": not latin, "golden": golden(rows),
                       "text_sha256": hashlib.sha256(text.encode()).hexdigest()})
            open("%s/xkb/%d.xkb" % (OUT, n), "w").write(text)
            json.dump({"rows": rows, "fx": compact_fx(fx)}, open("%s/tables/%d.json" % (OUT, n), "w"), separators=(",", ":"))
            index.append(it)
    json.dump(index, open(OUT + "/index.json", "w"), indent=0)
    json.dump({str(k): v for k, v in sorted(keysyms.items())}, open(OUT + "/keysyms.json", "w"))
    json.dump(failed, open(OUT + "/failed.json", "w"), indent=0)
    json.dump(problems, open(OUT + "/problems.json", "w"), indent=0)
    print(len(index), "layouts;", len(failed), "failed;", len(problems), "with rows that disagree;", len(keysyms), "keysyms")


main()
