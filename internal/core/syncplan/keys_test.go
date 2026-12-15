package syncplan

import "testing"

// The expected values in this file were produced by the old CLI's own functions
// (cloudinary_cli/utils/file_utils.py and api_utils.py, 1.18), run in a Python venv
// and pasted here.

func TestKeyMatchesOldNormalizeFileExtension(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a.JPEG", "a.jpg"},
		{"a.", "a"},
		{"a..", "a."},
		{".bashrc", ".bashrc"},
		{"..b.c", "..b.c"},
		{"a/b.c/d", "a/b.c/d"},
		{"x.TIF", "x.tiff"},
		{"a.mpg/3", "a.mpg/3"},
		{"f.Jpe", "f.jpg"},
		{".jpg", ".jpg"},
		{"a b.MID", "a b.midi"},
		{"dir.v2/file", "dir.v2/file"},
		{"IMG.JPG.JPEG", "IMG.JPG.jpg"},
		{"noext", "noext"},
		{"a.Heif", "a.heic"},
		{"a.webmda", "a.webm"},
		{"x/.hidden.PNG", "x/.hidden.png"},
		{"é.JpG", "é.jpg"},
		{"", ""},
	}
	for _, c := range cases {
		if got := Key(c.in); got != c.want {
			t.Errorf("Key(%q) = %q, old %q", c.in, got, c.want)
		}
	}
}

func TestKeyCoversEveryOldAlias(t *testing.T) {
	// FORMAT_ALIASES, file_utils.py:11-40, copied by reading.
	old := map[string]string{
		"jpeg": "jpg", "jpe": "jpg", "tif": "tiff", "ps": "eps", "ept": "eps", "eps3": "eps",
		"j2k": "jpc", "jxr": "wdp", "hdp": "wdp", "m4v": "mp4", "h264": "mp4", "asf": "wmv",
		"m2v": "mpeg", "m2t": "ts", "m2ts": "ts", "aif": "aiff", "aifc": "aiff", "mka": "webm",
		"webmda": "webm", "webmdv": "webm", "mp4dv": "mp4", "mp4da": "mp4", "opus": "ogg",
		"bmp2": "bmp", "bmp3": "bmp", "mpg/3": "mp3", "heif": "heic", "mid": "midi",
	}
	if len(old) != len(formatAliases) {
		t.Fatalf("%d aliases, old table has %d", len(formatAliases), len(old))
	}
	for from, to := range old {
		if formatAliases[from] != to {
			t.Errorf("alias %q = %q, old %q", from, formatAliases[from], to)
		}
	}
}

func TestPopulateDuplicateName(t *testing.T) {
	cases := []struct {
		in   string
		i    int
		want string
	}{
		{"x.jpg", 0, "x.jpg"},
		{"x.jpg", 1, "x (1).jpg"},
		{"x", 2, "x (2)"},
		{".bashrc", 1, ".bashrc (1)"},
		{"a/b.c", 3, "a/b (3).c"},
		{"", 1, " (1)"},
		{"a.b.c", 12, "a.b (12).c"},
	}
	for _, c := range cases {
		if got := populateDuplicateName(c.in, c.i); got != c.want {
			t.Errorf("populateDuplicateName(%q, %d) = %q, old %q", c.in, c.i, got, c.want)
		}
	}
}

func TestPosixRelPath(t *testing.T) {
	cases := []struct{ end, start, want string }{
		{"f/a.jpg", "f", "a.jpg"},
		{"a.jpg", "", "a.jpg"},
		{"f//a", "f", "a"},
		{"f/./a", "f", "a"},
		{"f/x/../a", "f", "a"},
		{"foobar/a", "foo", "../foobar/a"},
		{"f", "f", "."},
		{"f/a/b", "f/a", "b"},
	}
	for _, c := range cases {
		if got := posixRelPath(c.end, c.start); got != c.want {
			t.Errorf("posixRelPath(%q, %q) = %q, old %q", c.end, c.start, got, c.want)
		}
	}
}

func TestDestinationFolder(t *testing.T) {
	cases := []struct{ folder, key, want string }{
		{"", "a.jpg", ""},
		{"r", "a.jpg", "r"},
		{"r", "a/b/c.jpg", "r/a/b"},
		{"", "a/b.jpg", "a"},
		{"r/s", "x/y.png", "r/s/x"},
	}
	for _, c := range cases {
		if got := destinationFolder(c.folder, c.key); got != c.want {
			t.Errorf("destinationFolder(%q, %q) = %q, old %q", c.folder, c.key, got, c.want)
		}
	}
}

func TestRemoteKey(t *testing.T) {
	img := func(pid string) RemoteAsset {
		return RemoteAsset{PublicID: pid, Format: "jpg", ResourceType: "image", Type: "upload"}
	}
	dyn := func(folder, name string) RemoteAsset {
		a := img("rnd")
		a.AssetFolder, a.DisplayName, a.HasDisplayName = folder, name, true
		return a
	}
	withRT := func(a RemoteAsset, rt, typ, pid, format string) RemoteAsset {
		a.ResourceType, a.Type, a.PublicID, a.Format = rt, typ, pid, format
		return a
	}
	cases := []struct {
		name   string
		a      RemoteAsset
		folder string
		mode   Mode
		want   string
	}{
		// _relative_path and _relative_display_path, old code run with the working directory "/".
		{"fixed", img("f/a"), "f", ModeFixed, "a.jpg"},
		{"fixed root", img("a"), "", ModeFixed, "a.jpg"},
		{"fixed slashes around folder", img("f/a"), "/f/", ModeFixed, "a.jpg"},
		// From "/" the old code gives "../etc/p.jpg"; from /tmp, "../../etc/p.jpg". Either leaves
		// f.
		{"fixed climbs", img("f/x/../../../etc/p"), "f", ModeFixed, "../etc/p.jpg"},
		{"fixed double slash", img("f//a"), "f", ModeFixed, "a.jpg"},
		{"fixed dot segment", img("f/./a"), "f", ModeFixed, "a.jpg"},
		{"fixed prefix only", img("foobar/a"), "foo", ModeFixed, "../foobar/a.jpg"},
		{"fixed other folder", img("g/a"), "f", ModeFixed, "g/a.jpg"},
		{"fixed raw", withRT(img(""), "raw", "upload", "f/n.TXT", ""), "f", ModeFixed, "n.txt"},
		{"fixed fetch", withRT(img(""), "image", "fetch", "f/http://x/y.jpg", "jpg"), "f", ModeFixed, "http:/x/y.jpg"},
		{"fixed alias", withRT(img(""), "image", "upload", "f/a", "jpeg"), "f", ModeFixed, "a.jpg"},
		{"dynamic", dyn("f", "a"), "f", ModeDynamic, "a.jpg"},
		{"dynamic sub", dyn("f/s", "a"), "f", ModeDynamic, "s/a.jpg"},
		{"dynamic raw adds ext", withRT(dyn("f", "notes"), "raw", "upload", "x.TXT", ""), "f", ModeDynamic, "notes.txt"},
		{"dynamic raw keeps ext", withRT(dyn("f", "notes.txt"), "raw", "upload", "x.TXT", ""), "f", ModeDynamic, "notes.txt"},
		{"dynamic fetch", withRT(dyn("f", "a"), "image", "fetch", "rnd", "jpg"), "f", ModeDynamic, "a"},
		{"dynamic no format", withRT(dyn("f", "a"), "image", "upload", "rnd", ""), "f", ModeDynamic, "a"},
		{"dynamic no display name", img("rnd"), "f", ModeDynamic, ""},
		{"dynamic dotdot name", dyn("f", ".."), "f", ModeDynamic, "...jpg"},
		{"dynamic other folder", dyn("ff", "a"), "f", ModeDynamic, "../ff/a.jpg"},
		// Read, not run: the old code gave "../a.jpg" here unless run from "/" (see displayPath).
		{"dynamic root", dyn("", "a"), "", ModeDynamic, "a.jpg"},
	}
	for _, c := range cases {
		if got := RemoteKey(c.a, c.folder, c.mode); got != c.want {
			t.Errorf("%s: RemoteKey = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMatchesCandidate(t *testing.T) {
	cases := []struct {
		name, cand string
		want       bool
	}{
		{"x.jpg", "x.jpg", true},
		{"x (1).jpg", "x.jpg", true},
		{"x (12).jpg", "x.jpg", true},
		{"x (١).jpg", "x.jpg", true}, // Python's \d matches any decimal digit
		{"x ().jpg", "x.jpg", false},
		{"x (a).jpg", "x.jpg", false},
		{"x (1).png", "x.jpg", false},
		{"x(1).jpg", "x.jpg", false},
		{"notes.txt", "notes", false},
		{"notes (2)", "notes", true},
		{"xx (1).jpg", "x.jpg", false},
	}
	for _, c := range cases {
		if got := matchesCandidate(c.name, c.cand); got != c.want {
			t.Errorf("matchesCandidate(%q, %q) = %v", c.name, c.cand, got)
		}
	}
}
