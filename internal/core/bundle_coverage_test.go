package core

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/blob"
	"github.com/tildoc/tildoc/internal/config"
)

const (
	bID1  = "00000000-0000-0000-0000-00000000000a"
	bID2  = "00000000-0000-0000-0000-00000000000b"
	bID3  = "00000000-0000-0000-0000-00000000000c"
	bSHA1 = "1111111111111111111111111111111111111111111111111111111111111111"
	bSHA2 = "2222222222222222222222222222222222222222222222222222222222222222"
	bMD5  = "11111111111111111111111111111111"
)

func validManifest() *Manifest {
	root, parent := bID1, bID1
	return &Manifest{Format: BundleFormat, Version: BundleVersion, Kind: "space",
		Blobs: []MBlob{{SHA256: bSHA1, MD5: bMD5, Size: 3, Included: true}, {SHA256: bSHA2, MD5: bMD5, Size: 3}},
		Tags:  []MTag{{ID: bID1, Name: "Tag"}},
		Spaces: []MSpace{{ID: bID1, Folders: []MFolder{{ID: root}, {ID: bID2, ParentID: &parent, Name: "sub"}},
			Documents: []MDocument{{ID: bID1, CurrentVersion: 1, Versions: []MVersion{{Version: 1, SHA256: bSHA1, Source: "web"}},
				Links: []MLink{{ID: bID1, FolderID: &parent, Name: "a.txt"}}, Tags: []string{bID1}}}}}}
}

func TestValidManifestPasses(t *testing.T) {
	if err := validateManifest(validManifest(), false); err != nil {
		t.Fatal(err)
	}
}

func TestValidateManifestRefuses(t *testing.T) {
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	doc := func(m *Manifest) *MDocument { return &m.Spaces[0].Documents[0] }
	for name, mut := range map[string]func(*Manifest){
		"server kind":       func(m *Manifest) { m.Kind = "server" },
		"unknown kind":      func(m *Manifest) { m.Kind = "other" },
		"users":             func(m *Manifest) { m.Users = []MUser{{}} },
		"teams":             func(m *Manifest) { m.Teams = []MTeam{{}} },
		"access keys":       func(m *Manifest) { m.AccessKeys = []MAccessKey{{}} },
		"ssh keys":          func(m *Manifest) { m.SSHKeys = []MSSHKey{{}} },
		"imports":           func(m *Manifest) { m.Imports = []MImport{{}} },
		"backup":            func(m *Manifest) { m.Backup = &MBackup{} },
		"settings":          func(m *Manifest) { m.Settings = &MSettings{} },
		"two spaces":        func(m *Manifest) { m.Spaces = append(m.Spaces, m.Spaces[0]) },
		"no space":          func(m *Manifest) { m.Spaces = nil },
		"collection, space": func(m *Manifest) { m.Kind = "collection"; m.Collections = []MCollection{{ID: bID1, Name: "c"}} },
		"blob hash":         func(m *Manifest) { m.Blobs[0].SHA256 = "abc" },
		"blob traversal":    func(m *Manifest) { m.Blobs[0].SHA256 = "../../" + strings.Repeat("a", 58) },
		"upper case hash":   func(m *Manifest) { m.Blobs[0].SHA256 = strings.ToUpper(strings.Repeat("a", 64)) },
		"blob md5":          func(m *Manifest) { m.Blobs[0].MD5 = "abc" },
		"negative size":     func(m *Manifest) { m.Blobs[0].Size = -1 },
		"duplicate blob":    func(m *Manifest) { m.Blobs[1].SHA256 = m.Blobs[0].SHA256 },
		"derivative source": func(m *Manifest) {
			m.Derivatives = []MDerivative{{Source: bSHA2 + "x", Derived: bSHA1, Input: bSHA1, Kind: "k"}}
		},
		"derivative no kind":  func(m *Manifest) { m.Derivatives = []MDerivative{{Source: bSHA1, Derived: bSHA2, Input: bSHA1}} },
		"tag id":              func(m *Manifest) { m.Tags[0].ID = "x" },
		"tag name":            func(m *Manifest) { m.Tags[0].Name = " " },
		"tag color":           func(m *Manifest) { m.Tags[0].Color = "red" },
		"space id":            func(m *Manifest) { m.Spaces[0].ID = "x" },
		"folder id":           func(m *Manifest) { m.Spaces[0].Folders[1].ID = "x" },
		"folder twice":        func(m *Manifest) { m.Spaces[0].Folders[1].ID = bID1 },
		"no root":             func(m *Manifest) { m.Spaces[0].Folders[0].ParentID = str(bID2) },
		"two roots":           func(m *Manifest) { m.Spaces[0].Folders[1].ParentID = nil; m.Spaces[0].Folders[1].Name = "" },
		"named root":          func(m *Manifest) { m.Spaces[0].Folders[0].Name = "root" },
		"folder name":         func(m *Manifest) { m.Spaces[0].Folders[1].Name = ".." },
		"folder with slash":   func(m *Manifest) { m.Spaces[0].Folders[1].Name = "a/b" },
		"unknown parent":      func(m *Manifest) { m.Spaces[0].Folders[1].ParentID = str(bID3) },
		"document id":         func(m *Manifest) { doc(m).ID = "x" },
		"document twice":      func(m *Manifest) { m.Spaces[0].Documents = append(m.Spaces[0].Documents, m.Spaces[0].Documents[0]) },
		"no versions":         func(m *Manifest) { doc(m).Versions = nil },
		"current missing":     func(m *Manifest) { doc(m).CurrentVersion = 9 },
		"version zero":        func(m *Manifest) { doc(m).Versions[0].Version = 0; doc(m).CurrentVersion = 0 },
		"unknown blob":        func(m *Manifest) { doc(m).Versions[0].SHA256 = strings.Repeat("3", 64) },
		"unknown source":      func(m *Manifest) { doc(m).Versions[0].Source = "virus" },
		"restore from future": func(m *Manifest) { doc(m).Versions[0].Source = "restore"; doc(m).Versions[0].RestoredFrom = num(1) },
		"restored not restore": func(m *Manifest) {
			v := MVersion{Version: 2, SHA256: bSHA1, Source: "web", RestoredFrom: num(1)}
			doc(m).Versions = append(doc(m).Versions, v)
		},
		"versions out of order": func(m *Manifest) {
			doc(m).Versions = append(doc(m).Versions, MVersion{Version: 1, SHA256: bSHA1, Source: "web"})
		},
		"link id":            func(m *Manifest) { doc(m).Links[0].ID = "x" },
		"long original path": func(m *Manifest) { doc(m).Links[0].OriginalPath = strings.Repeat("a", 4097) },
		"link name":          func(m *Manifest) { doc(m).Links[0].Name = "../evil" },
		"link empty name":    func(m *Manifest) { doc(m).Links[0].Name = "" },
		"link outside":       func(m *Manifest) { doc(m).Links[0].FolderID = str(bID3) },
		"unknown tag":        func(m *Manifest) { doc(m).Tags = []string{bID3} },
		"collection id":      func(m *Manifest) { m.Collections = []MCollection{{ID: "x", Name: "c"}} },
		"collection name":    func(m *Manifest) { m.Collections = []MCollection{{ID: bID1, Name: ""}} },
		"collection tag":     func(m *Manifest) { m.Collections = []MCollection{{ID: bID1, Name: "c", TagID: str(bID3)}} },
		"collection item": func(m *Manifest) {
			m.Collections = []MCollection{{ID: bID1, Name: "c", Items: []MItem{{DocumentID: bID3}}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := validManifest()
			mut(m)
			err := validateManifest(m, false)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestFolderCycleIsRefused(t *testing.T) {
	m := validManifest()
	a, b := bID2, bID3
	m.Spaces[0].Folders = append(m.Spaces[0].Folders, MFolder{ID: bID3, ParentID: &a, Name: "c"})
	m.Spaces[0].Folders[1].ParentID = &b
	if err := validateManifest(m, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
}

func TestManifestKinds(t *testing.T) {
	m := validManifest()
	m.Kind = "server"
	if err := validateManifest(m, true); err != nil {
		t.Fatal(err)
	}
	if err := validateManifest(validManifest(), true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a space bundle is no server backup: %v", err)
	}
	c := validManifest()
	c.Kind, c.Spaces = "collection", nil
	c.Collections = []MCollection{{ID: bID1, Name: "c"}}
	if err := validateManifest(c, false); err != nil {
		t.Fatal(err)
	}
}

// tarOf builds an archive of name, content pairs.
func tarOf(t *testing.T, entries ...[2]string) *tar.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := w.WriteHeader(&tar.Header{Name: e[0], Mode: 0o600, Size: int64(len(e[1]))}); err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(e[1]))
	}
	w.Close()
	return tar.NewReader(&buf)
}

func manifestJSON(t *testing.T, mut func(map[string]any)) string {
	t.Helper()
	m := map[string]any{"format": BundleFormat, "version": BundleVersion, "kind": "space"}
	if mut != nil {
		mut(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadManifest(t *testing.T) {
	if m, err := readManifest(tarOf(t, [2]string{manifestName, manifestJSON(t, nil)})); err != nil || m.Kind != "space" {
		t.Fatalf("%+v %v", m, err)
	}
	for name, tr := range map[string]*tar.Reader{
		"empty":          tarOf(t),
		"not tar":        tar.NewReader(strings.NewReader("definitely not a tar archive")),
		"wrong first":    tarOf(t, [2]string{"blobs/x", "y"}),
		"empty manifest": tarOf(t, [2]string{manifestName, ""}),
		"not json":       tarOf(t, [2]string{manifestName, "{"}),
		"unknown field":  tarOf(t, [2]string{manifestName, manifestJSON(t, func(m map[string]any) { m["evil"] = true })}),
		"other format":   tarOf(t, [2]string{manifestName, manifestJSON(t, func(m map[string]any) { m["format"] = "zip" })}),
		"old version":    tarOf(t, [2]string{manifestName, manifestJSON(t, func(m map[string]any) { m["version"] = BundleVersion - 1 })}),
		"newer version":  tarOf(t, [2]string{manifestName, manifestJSON(t, func(m map[string]any) { m["version"] = BundleVersion + 1 })}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readManifest(tr); !errors.Is(err, ErrInvalid) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func bundleService(t *testing.T) *Service {
	t.Helper()
	l, err := blob.NewLocal(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Blobs: l, Cfg: &config.Config{MaxUploadBytes: 1 << 20}}
}

const (
	abcSHA = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	xyzSHA = "3608bca1e44ea6c4d268eb6db02260269892c0b42b86bbf1e77a6fa16c3c9282"
)

func TestReadEntries(t *testing.T) {
	blobs := func() *Manifest {
		return &Manifest{Blobs: []MBlob{
			{SHA256: abcSHA, MD5: bMD5, Size: 3, Included: true, TextPlugin: "p"},
			{SHA256: xyzSHA, MD5: bMD5, Size: 3},
		}}
	}
	for name, tc := range map[string]struct {
		entries [][2]string
		ok      bool
	}{
		"valid":             {[][2]string{{"blobs/" + abcSHA, "abc"}, {"text/" + abcSHA, "words"}}, true},
		"content mismatch":  {[][2]string{{"blobs/" + abcSHA, "abd"}}, false},
		"size mismatch":     {[][2]string{{"blobs/" + abcSHA, "abcd"}}, false},
		"not listed":        {[][2]string{{"blobs/" + strings.Repeat("9", 64), "abc"}}, false},
		"not included":      {[][2]string{{"blobs/" + xyzSHA, "xyz"}}, false},
		"twice":             {[][2]string{{"blobs/" + abcSHA, "abc"}, {"blobs/" + abcSHA, "abc"}}, false},
		"text without blob": {[][2]string{{"text/" + strings.Repeat("9", 64), "w"}}, false},
		"text not declared": {[][2]string{{"text/" + xyzSHA, "w"}}, false},
		"traversal":         {[][2]string{{"../../etc/passwd", "x"}}, false},
		"blob traversal":    {[][2]string{{"blobs/../../x", "abc"}}, false},
		"unknown entry":     {[][2]string{{"other", "x"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := bundleService(t)
			br := newBundleReader(s, blobs())
			err := br.readEntries(tarOf(t, tc.entries...), nil)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				if br.newBlobs != 1 || br.texts[abcSHA] != "words" {
					t.Fatalf("%d blobs, %q", br.newBlobs, br.texts[abcSHA])
				}
				return
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestReadEntriesSkipUnknown(t *testing.T) {
	s := bundleService(t)
	br := newBundleReader(s, &Manifest{})
	br.skipUnknown = true
	unknown := strings.Repeat("9", 64)
	if err := br.readEntries(tarOf(t, [2]string{"blobs/" + unknown, "x"}, [2]string{"text/" + unknown, "x"}), nil); err != nil {
		t.Fatal(err)
	}
	if err := br.readEntries(tarOf(t, [2]string{"blobs/nothex", "x"}), nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("names that are no hash are never skipped: %v", err)
	}
}

func TestReadEntriesProgress(t *testing.T) {
	s := bundleService(t)
	br := newBundleReader(s, &Manifest{Blobs: []MBlob{{SHA256: abcSHA, MD5: bMD5, Size: 3, Included: true}}})
	var got []string
	if err := br.readEntries(tarOf(t, [2]string{"blobs/" + abcSHA, "abc"}), func(f float64) {
		got = append(got, strconv.FormatFloat(f, 'f', 2, 64))
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "1.00" {
		t.Fatalf("%v", got)
	}
}
