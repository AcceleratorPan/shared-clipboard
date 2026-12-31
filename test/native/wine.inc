// Wine has no PowerShell. The helper takes raw UTF-16LE from a file so
// 3 MB texts don't have to fit in a Windows command line.
func (c *check) clip(ctx context.Context, action, data string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 12*time.Second)
	defer stop()
	helper := filepath.Join(filepath.Dir(c.exe), "helper.exe")
	switch action {
	case "read", "paths":
		format := "CF_UNICODETEXT"
		if action == "paths" {
			format = "CF_HDROP"
		}
		b, err := exec.CommandContext(ctx, helper, "dump", format).Output()
		if err != nil || len(b) == 0 {
			return "", err
		}
		if action == "paths" {
			if len(b) < 20 || binary.LittleEndian.Uint32(b[:4]) != 20 || b[16] != 1 {
				return "", errors.New("invalid wide DROPFILES header")
			}
			b = b[20:]
		}
		units := make([]uint16, len(b)/2)
		if err := binary.Read(bytes.NewReader(b), binary.LittleEndian, units); err != nil {
			return "", err
		}
		value := strings.TrimRight(string(utf16.Decode(units)), "\x00")
		return strings.ReplaceAll(value, "\x00", "\n"), nil
	case "files", "cut":
		effect := "1"
		if action == "cut" {
			effect = "2"
		}
		args := append([]string{"files", effect}, strings.Split(data, "\n")...)
		return "", exec.CommandContext(ctx, helper, args...).Run()
	}
	op := "text"
	if action == "secret" {
		op = "exclude"
	}
	if action == "text" {
		data = strings.ReplaceAll(data, "\n", "\r\n")
	}
	path := filepath.Join(c.dir, "text.bin")
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, utf16.Encode([]rune(data+"\x00")))
	if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
		return "", err
	}
	return "", exec.CommandContext(ctx, helper, op, path).Run()
}
