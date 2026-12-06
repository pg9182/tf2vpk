// Package pack writes a new VPK from a folder, optionally in R1Delta's layout.
package pack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pg9182/tf2vpk"
	"github.com/pg9182/tf2vpk/cmd/root"
	"github.com/pg9182/tf2vpk/vpkutil"
	"github.com/spf13/cobra"
)

var Flags struct {
	Source  string
	Output  string
	Name    string
	Prefix  string
	R1Delta bool
	Zstd    bool
	Force   bool
	Verbose bool
}

var Command = &cobra.Command{
	GroupID: root.GroupVPKRepack.ID,
	Use:     "pack src_dir out_dir name",
	Short:   "Packs a directory into a new VPK (english<name>_dir.vpk and <name>_000.vpk)",
	Long: `Packs a directory into a new VPK

name is the archive name without the index, such as client_mp_foo.bsp.pak000.
Flags come from .vpkflags in src_dir if it exists (see init), otherwise every
file gets load flags 0x101 and no texture flags. Files matching .vpkignore are
left out.

--r1delta writes R1Delta's revpk layout: 0 between a file's chunks and one more
NUL after the tree. --zstd compresses chunks with zstd behind R1Delta's marker;
only R1Delta reads those. Data always goes to the VPK's own _000 archive, never
to R1Delta's shared delta_common archive.
`,
	Args: cobra.ExactArgs(3),
	Run: func(cmd *cobra.Command, args []string) {
		Flags.Source, Flags.Output, Flags.Name = args[0], args[1], args[2]
		main()
	},
}

func init() {
	Command.Flags().StringVar(&Flags.Prefix, "prefix", "english", "directory VPK prefix")
	Command.Flags().BoolVar(&Flags.R1Delta, "r1delta", false, "write R1Delta's revpk layout")
	Command.Flags().BoolVar(&Flags.Zstd, "zstd", false, "compress chunks with R1Delta's zstd marker (R1Delta only)")
	Command.Flags().BoolVarP(&Flags.Force, "force", "f", false, "overwrite existing output")
	Command.Flags().BoolVarP(&Flags.Verbose, "verbose", "v", false, "list files as they are packed")
	root.Command.AddCommand(Command)
}

func main() {
	if err := pack(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func pack() error {
	if Flags.Zstd && !Flags.R1Delta {
		fmt.Fprintf(os.Stderr, "warning: --zstd chunks load only in R1Delta\n")
	}
	if strings.ContainsAny(Flags.Name, `/\:`) || !strings.HasSuffix(Flags.Name, ".pak000") {
		return fmt.Errorf("name must look like client_mp_foo.bsp.pak000")
	}

	var flags vpkutil.VPKFlags
	if err := flags.ParseFile(filepath.Join(Flags.Source, vpkutil.VPKFlagsFilename)); errors.Is(err, fs.ErrNotExist) {
		if err := flags.Add("/", 0x101, 0); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("read vpkflags: %w", err)
	}
	var ignore vpkutil.VPKIgnore
	if err := ignore.ParseFile(filepath.Join(Flags.Source, vpkutil.VPKIgnoreFilename)); errors.Is(err, fs.ErrNotExist) {
		ignore.AddDefault()
	} else if err != nil {
		return fmt.Errorf("read vpkignore: %w", err)
	}

	ref := tf2vpk.ValvePakRef{Path: Flags.Output, Prefix: Flags.Prefix, Name: Flags.Name}
	dirPath, blockPath := ref.Resolve(tf2vpk.ValvePakIndexDir), ref.Resolve(0)
	if err := os.MkdirAll(Flags.Output, 0777); err != nil {
		return err
	}
	mode := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if !Flags.Force {
		mode |= os.O_EXCL
	}
	block, err := os.OpenFile(blockPath, mode, 0666)
	if err != nil {
		return fmt.Errorf("create block: %w", err)
	}
	defer block.Close()

	dir := tf2vpk.ValvePakDir{
		Magic:        tf2vpk.ValvePakMagic,
		MajorVersion: tf2vpk.ValvePakVersionMajor,
		MinorVersion: tf2vpk.ValvePakVersionMinor,
	}
	if Flags.R1Delta {
		dir.TreePadding = 1
	}
	var offset uint64
	err = filepath.WalkDir(Flags.Source, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(Flags.Source, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if ignore.Match(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || path.Ext(rel) == "" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		load, texture := flags.Match(rel)
		crc := tf2vpk.NewCRC()
		crc.Write(data)
		f := tf2vpk.ValvePakFile{Path: strings.ToLower(rel), CRC32: crc.Sum32(), Index: 0, R1DeltaSeparator: Flags.R1Delta}
		for start := 0; start < len(data) || start == 0; start += int(tf2vpk.ValvePakMaxChunkUncompressedSize) {
			end := min(start+int(tf2vpk.ValvePakMaxChunkUncompressedSize), len(data))
			raw := data[start:end]
			stored := raw
			if Flags.Zstd && len(raw) > 0 {
				if z := tf2vpk.CompressR1DeltaZstd(raw); z != nil {
					stored = z
				}
			}
			if _, err := block.Write(stored); err != nil {
				return err
			}
			f.Chunk = append(f.Chunk, tf2vpk.ValvePakChunk{
				LoadFlags: load, TextureFlags: texture, Offset: offset,
				CompressedSize: uint64(len(stored)), UncompressedSize: uint64(len(raw)),
			})
			offset += uint64(len(stored))
			if len(data) == 0 {
				break
			}
		}
		if len(data) == 0 && !Flags.R1Delta {
			return fmt.Errorf("%s: empty files need --r1delta (retail VPKs never hold one)", rel)
		}
		if Flags.Verbose {
			fmt.Fprintf(os.Stderr, "%s\n", f.Path)
		}
		dir.File = append(dir.File, f)
		return nil
	})
	if err != nil {
		return err
	}
	if len(dir.File) == 0 {
		return fmt.Errorf("no files to pack in %s", Flags.Source)
	}
	if err := dir.SortFiles(); err != nil {
		return err
	}
	if err := block.Close(); err != nil {
		return err
	}
	out, err := os.OpenFile(dirPath, mode, 0666)
	if err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	if err := dir.Serialize(out); err != nil {
		out.Close()
		return fmt.Errorf("write dir: %w", err)
	}
	if err := out.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "packed %d files into %s\n", len(dir.File), dirPath)
	return nil
}
