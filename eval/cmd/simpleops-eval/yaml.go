package main

import (
	"os"

	"gopkg.in/yaml.v3"
)

func readYAML(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(raw, out)
}
