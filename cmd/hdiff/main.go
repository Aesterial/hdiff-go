package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	hdiffgo "github.com/aesterial/hdiff-go"
	"github.com/aesterial/hdiff-go/patch"
	"github.com/aesterial/hdiff-go/routines"
)

func run(args []string, out io.Writer, stderr io.Writer) error {
	flags := flag.NewFlagSet("hdiff", flag.ContinueOnError)
	flags.SetOutput(stderr)
	threads := flags.Uint("threads", 1, "pipeline thread count")
	budget := flags.Uint("budget", 64, "pipeline memory budget in MiB")
	kr := flags.Bool("kr", false, "apply a Kuro directory patch")
	create_kr := flags.Bool("create-kr", false, "create a Kuro directory patch (old new diff)")
	create := flags.Bool("create", false, "create a file or directory patch (old new diff)")
	format := flags.String("format", "", "HDIFF13, HDIFFSF20, HDIFFW26, HDIFF19, KrDiff, BSDIFF40, ENDSLEY/BSDIFF43, VCDIFF, Xdelta3 or Open-VCDIFF")
	compression := flags.String("compression", "", "HDiff compression (none, zstd, zlib, bz2, lzma, lzma2, lz4, brotli, tuz)")
	checksum := flags.String("checksum", "", "checksum for HDIFF19, HDIFFW26 or Open-VCDIFF")
	window_size := flags.Int("window", 0, "window or step size in bytes")
	interleaved := flags.Bool("interleaved", false, "interleave Open-VCDIFF sections")
	secondary := flags.String("secondary", "", "Xdelta3 secondary compression (none, lzma, djw, fgk)")
	app_header := flags.String("app-header", "", "Xdelta3 application header")
	raw := flags.Bool("raw", false, "write uncompressed ENDSLEY/BSDIFF43")
	info_only := flags.Bool("info", false, "inspect a patch (diff)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: hdiff [-threads N] [-budget MiB] [-kr] old diff out")
		fmt.Fprintln(stderr, "       hdiff -create [-format name] [options] old new diff")
		fmt.Fprintln(stderr, "       hdiff -create-kr old new diff")
		fmt.Fprintln(stderr, "       hdiff -info diff")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	modes := 0
	for _, enabled := range []bool{*kr, *create, *create_kr, *info_only} {
		if enabled {
			modes++
		}
	}
	if modes > 1 {
		return fmt.Errorf("choose only one of -kr, -create, -create-kr or -info")
	}
	if !*create && (*format != "" || *compression != "" || *checksum != "" || *window_size != 0 || *interleaved || *secondary != "" || *app_header != "" || *raw) {
		return fmt.Errorf("patch creation options require -create")
	}
	if *info_only {
		if flags.NArg() != 1 {
			return fmt.Errorf("-info expects one patch path")
		}
		file, err := os.Open(flags.Arg(0))
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := hdiffgo.ParseHeaderInfo(file, flags.Arg(0))
		if err != nil {
			return err
		}
		format := info.HeaderMagic
		if info.Reference != nil {
			format = "HDIFF19"
		}
		compression, checksum := info.Compression.String(), info.Checksum.String()
		if compression == "" {
			compression = "none"
		}
		if checksum == "" {
			checksum = "none"
		}
		if _, err = fmt.Fprintf(out, "format=%s", format); err != nil {
			return err
		}
		if info.Reference != nil {
			ref := info.Reference
			if _, err = fmt.Fprintf(out, " payload=%s oldFiles=%d newFiles=%d", info.HeaderMagic, ref.InputRefFileCount, ref.OutputRefFileCount); err != nil {
				return err
			}
		}
		if info.VCDiff != nil && info.VCDiff.Secondary != 0 {
			switch info.VCDiff.Secondary {
			case 1:
				compression = "djw"
			case 2:
				compression = "lzma"
			case 16:
				compression = "fgk"
			default:
				compression = fmt.Sprint(info.VCDiff.Secondary)
			}
		}
		old_size := "unknown"
		if info.OldSize >= 0 {
			old_size = fmt.Sprint(info.OldSize)
		}
		if _, err = fmt.Fprintf(out, " directory=%t compression=%s checksum=%s old=%s new=%d", info.Reference != nil, compression, checksum, old_size, info.NewSize); err != nil {
			return err
		}
		if info.BSDiff == nil && info.VCDiff == nil {
			if _, err = fmt.Fprintf(out, " covers=%d", info.ChunkInfo.CoverCount); err != nil {
				return err
			}
		}
		if info.VCDiff != nil {
			version := "0"
			if info.VCDiff.Version == 'S' {
				version = "S"
			}
			if _, err = fmt.Fprintf(out, " version=%s windows=%d", version, info.VCDiff.WindowCount); err != nil {
				return err
			}
		}
		if info.Window != nil {
			if _, err = fmt.Fprintf(out, " windows=%d", info.Window.WindowCount); err != nil {
				return err
			}
		}
		_, err = fmt.Fprintln(out)
		return err
	}
	if flags.NArg() != 3 {
		flags.Usage()
		return fmt.Errorf("expected three paths")
	}
	if *create_kr {
		return patch.CreateKrDirectoryFiles(flags.Arg(0), flags.Arg(1), flags.Arg(2))
	}
	if *threads == 0 || *budget > ^uint(0)>>20 {
		return fmt.Errorf("invalid thread count or memory budget")
	}
	options := *routines.DefaultOptions().WithThreads(*threads).WithBudget(*budget << 20)
	if *kr {
		return patch.ApplyKrDirectoryFiles(flags.Arg(0), flags.Arg(1), flags.Arg(2), options)
	}
	old, err := os.Stat(flags.Arg(0))
	if err != nil {
		return err
	}
	if *create {
		settings := patch.CreateOptions{
			Compression: hdiffgo.ParseCompression(*compression),
			Checksum:    hdiffgo.ParseMode(*checksum),
			WindowSize:  *window_size,
			Interleaved: *interleaved,
			Secondary:   *secondary,
			AppHeader:   *app_header,
			Raw:         *raw,
		}
		switch strings.ToUpper(*format) {
		case "", "HDIFF13":
			settings.Format = patch.HDIFF13
		case "HDIFFSF20", "HDIFFW26", "HDIFF19", "BSDIFF40", "VCDIFF":
			settings.Format = patch.Format(strings.ToUpper(*format))
		case "BSDIFF43", "ENDSLEY/BSDIFF43":
			settings.Format = patch.BSDIFF43
		case "XDELTA3":
			settings.Format = patch.Xdelta3
		case "OPEN-VCDIFF", "OPENVCDIFF":
			settings.Format = patch.OpenVCDIFF
		case "KRDIFF":
			settings.Format = patch.KrDiff
		default:
			return fmt.Errorf("unknown patch format %q", *format)
		}
		if *compression == "" && strings.HasPrefix(string(settings.Format), "HDIFF") {
			settings.Compression = hdiffgo.Zstd
		}
		if *checksum == "" && (old.IsDir() || settings.Format == patch.HDIFFW26) && settings.Format != patch.KrDiff {
			settings.Checksum = hdiffgo.CheckFadler64
		}
		if old.IsDir() {
			return patch.CreateDirectoryFiles(flags.Arg(0), flags.Arg(1), flags.Arg(2), settings)
		}
		return patch.CreateFile(flags.Arg(0), flags.Arg(1), flags.Arg(2), settings)
	}
	if old.IsDir() {
		return patch.ApplyDirectoryFiles(flags.Arg(0), flags.Arg(1), flags.Arg(2), options)
	}
	return patch.ApplyFile(flags.Arg(0), flags.Arg(1), flags.Arg(2), options)
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "hdiff:", err)
		os.Exit(1)
	}
}
