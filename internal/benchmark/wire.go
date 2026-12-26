package benchmark

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"time"
)

var errFrame = errors.New("invalid benchmark frame")

type frame struct {
	Sustained                  bool          `json:",omitempty"`
	WindowBytes                uint64        `json:",omitempty"`
	Remaining                  time.Duration `json:",omitempty"`
	Bidirectional              bool
	Version                    int
	Kind, ID, Token, Direction string
	Seq, Bytes                 uint64
	Round, Flows               int
	Time                       time.Time
	Profile                    Profile
}

func writeFrame(w io.Writer, f frame) error {
	f.Version = 1
	f.Time = time.Now().UTC()
	b, e := json.Marshal(f)
	if e != nil || len(b) > 8192 {
		return errFrame
	}
	if e = binary.Write(w, binary.BigEndian, uint32(len(b))); e != nil {
		return e
	}
	_, e = w.Write(b)
	return e
}
func strict(raw []byte, x any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(x) != nil || d.Decode(new(any)) != io.EOF {
		return errFrame
	}
	return nil
}
func readFrame(r io.Reader) (frame, error) {
	var f frame
	var size uint32
	if e := binary.Read(r, binary.BigEndian, &size); e != nil {
		return f, e
	}
	if size == 0 || size > 8192 {
		return f, errFrame
	}
	b := make([]byte, size)
	if _, e := io.ReadFull(r, b); e != nil {
		return f, e
	}
	if strict(b, &f) != nil || f.Version != 1 || f.Kind == "" || time.Since(f.Time).Abs() > time.Minute {
		return f, errFrame
	}
	return f, nil
}
