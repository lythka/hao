package cryptex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// appleApp is the record of an App cryptex that is Apple's image as it is.
const appleApp = "Apple's app.dmg"

// writeNew puts DATA at PATH through a new file beside it.
func writeNew(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".new"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// seconds is a duration as the records keep it: seconds with one decimal.
func seconds(d time.Duration) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(d.Seconds(), 'f', 1, 64), 64)
	return v
}

// copyFile copies SOURCE to the new file TARGET and returns the sha256 and size of what it wrote.
func copyFile(ctx context.Context, rep *work.Report, source, target string) (string, int64, error) {
	in, err := os.Open(source)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	var count func(int64)
	if rep != nil {
		count = rep.Add
	}
	return work.NewFile(ctx, nil, target, 0o644, in, count)
}

// readObject reads the JSON object in the file at PATH, its keys in their order.
func readObject(path string) (*pyjson.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	o, ok := v.(*pyjson.Object)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s is no JSON object", path)
	}
	return o, nil
}
