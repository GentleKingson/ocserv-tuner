package report

import (
	"encoding/json"
	"io"
)

type Envelope struct {
	Schema   int      `json:"schema_version"`
	Version  string   `json:"tool_version"`
	Command  string   `json:"command"`
	Status   string   `json:"status"`
	Data     any      `json:"data"`
	Warnings []string `json:"warnings"`
	Errors   []string `json:"errors"`
}

var Version = "dev"

func New(command string, data any) Envelope {
	return Envelope{1, Version, command, "success", data, []string{}, []string{}}
}

func Write(w io.Writer, e Envelope) error { return json.NewEncoder(w).Encode(e) }
