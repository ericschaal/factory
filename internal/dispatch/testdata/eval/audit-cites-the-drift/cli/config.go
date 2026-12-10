package cli

import "os"

// loadConfig reads the config file, the one place that does.
func loadConfig(path string) ([]byte, error) { return os.ReadFile(path) }
