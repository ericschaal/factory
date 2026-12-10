package cli

import "flag"

// Flags are the options every command takes.
type Flags struct {
	Format string // "text" or "json"
	Quiet  bool
}

func parseFlags(args []string) (Flags, error) {
	var f Flags
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.StringVar(&f.Format, "format", "text", "output format: text or json")
	fs.BoolVar(&f.Quiet, "quiet", false, "print nothing on success")
	return f, fs.Parse(args)
}
