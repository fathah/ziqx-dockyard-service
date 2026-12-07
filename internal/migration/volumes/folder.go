package volumes

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

// The caller derives the host path from an enrolled project or a private staging
// directory. The same isolated worker verifies hidden files, links and metadata.
func folderWorker(ctx context.Context, c config.Config, dir, mode string, in io.Reader, out io.Writer, extra ...string) error {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, ",\n\r") {
		return model.Fail("MIGRATION_FILE_UNSAFE")
	}
	return (engine{c}).runMountedWorker(ctx, "type=bind,src="+dir+",dst=/data", mode, in, out, extra...)
}
func ScanFolder(ctx context.Context, c config.Config, dir string) (Tree, error) {
	var tree Tree
	result := limited{max: 1024}
	if err := folderWorker(ctx, c, dir, "scan", nil, writer{&result}); err != nil {
		return tree, err
	}
	if json.Unmarshal(result.Bytes(), &tree) != nil || !tree.valid() {
		return tree, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	return tree, nil
}
func ExportFolder(ctx context.Context, c config.Config, dir string, out io.Writer) error {
	return folderWorker(ctx, c, dir, "export", nil, out)
}
func RestoreFolder(ctx context.Context, c config.Config, dir string, tree Tree, in io.Reader) error {
	if !tree.valid() {
		return model.Fail("MIGRATION_VERIFY_FAILED")
	}
	return folderWorker(ctx, c, dir, "restore", in, io.Discard, strconv.FormatInt(tree.Bytes, 10), strconv.FormatInt(tree.Entries, 10))
}
