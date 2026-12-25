package transaction

// macOS only runs fixture and replay tests. Production writes require Linux.
func attributes(string) (map[string][]byte, error)  { return nil, nil }
func setAttributes(string, map[string][]byte) error { return nil }
