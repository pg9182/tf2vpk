package tf2vpk

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestR1DeltaRoundTrip checks that every directory VPK in $TF2VPK_R1DELTA_DIR
// (an R1Delta Titanfall vpk folder) parses and re-serializes byte for byte.
func TestR1DeltaRoundTrip(t *testing.T) {
	dir := os.Getenv("TF2VPK_R1DELTA_DIR")
	if dir == "" {
		t.Skip("TF2VPK_R1DELTA_DIR not set")
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*_dir.vpk"))
	if len(names) == 0 {
		t.Fatalf("no directory VPKs in %s", dir)
	}
	for _, name := range names {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var d ValvePakDir
		if err := d.Deserialize(bytes.NewReader(src)); err != nil {
			t.Errorf("%s: %v", filepath.Base(name), err)
			continue
		}
		var out bytes.Buffer
		if err := d.Serialize(&out); err != nil {
			t.Errorf("%s: serialize: %v", filepath.Base(name), err)
			continue
		}
		if !bytes.Equal(out.Bytes(), src) {
			t.Errorf("%s: round trip differs (%d bytes in, %d out)", filepath.Base(name), len(src), out.Len())
		}
	}
	t.Logf("%d directory VPKs round-trip", len(names))
}

func TestR1DeltaZstdChunk(t *testing.T) {
	src := bytes.Repeat([]byte("titanfall "), 10000)
	z := CompressR1DeltaZstd(src)
	if z == nil || binary.LittleEndian.Uint64(z) != R1DeltaZstdMarker {
		t.Fatal("expected marker-prefixed zstd chunk")
	}
	c := ValvePakChunk{CompressedSize: uint64(len(z)), UncompressedSize: uint64(len(src))}
	r, err := c.CreateReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, src) {
		t.Fatalf("decode mismatch: %v", err)
	}
	if CompressR1DeltaZstd([]byte{1, 2, 3}) != nil {
		t.Fatal("incompressible chunk should be stored")
	}
}

func TestR1DeltaSeparator(t *testing.T) {
	f := ValvePakFile{Path: "maps/x.bsp", Index: ValvePakIndexR1Delta, R1DeltaSeparator: true, Chunk: []ValvePakChunk{
		{LoadFlags: 0x101, Offset: 0, CompressedSize: 4, UncompressedSize: 4},
		{LoadFlags: 0x101, Offset: 4, CompressedSize: 4, UncompressedSize: 4},
	}}
	var b bytes.Buffer
	if err := f.Serialize(&b); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	if binary.LittleEndian.Uint16(raw[8+30:]) != 0 {
		t.Fatal("expected 0 separator")
	}
	var g ValvePakFile
	if err := g.Deserialize(bytes.NewReader(raw), f.Path); err != nil || !g.R1DeltaSeparator || g.Index != ValvePakIndexR1Delta {
		t.Fatalf("round trip: %v %+v", err, g)
	}
	ref := ValvePakRef{Path: "vpk", Prefix: "english", Name: "server_mp_box.bsp.pak000"}
	if p := ref.Resolve(ValvePakIndexR1Delta); filepath.Base(p) != "server_mp_delta_common.bsp.pak000_000.vpk" {
		t.Fatal(p)
	}
}
