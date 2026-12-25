//go:build !darwin

package core

const statPart = 512

func statDir(string) map[string]stat { return nil } // one lstat for each file is fast enough
