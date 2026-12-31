package server

import "os"

func openItem(path string) (*os.File, error) { return os.Open(path) }
