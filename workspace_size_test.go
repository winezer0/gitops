package gitops

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type workspaceInfoEntry struct {
	fs.DirEntry
	info func() (fs.FileInfo, error)
}

func (entry workspaceInfoEntry) Info() (fs.FileInfo, error) { return entry.info() }

func TestWorkspaceSizePackRenamePolicies(t *testing.T) {
	for _, test := range []struct {
		name   string
		policy workspaceSizePolicy
		want   error
	}{
		{"live", workspaceSizeLive, nil},
		{"strict", workspaceSizeStrict, fs.ErrNotExist},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			temporary := filepath.Join(root, "tmp_pack_1")
			published := filepath.Join(root, "pack-1.pack")
			if err := os.WriteFile(temporary, []byte("12345"), 0600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(temporary)
			if err != nil {
				t.Fatal(err)
			}
			entry := workspaceInfoEntry{DirEntry: fs.FileInfoToDirEntry(info), info: func() (fs.FileInfo, error) {
				if err := os.Rename(temporary, published); err != nil {
					return nil, err
				}
				return os.Lstat(temporary)
			}}
			scan := workspaceSizeScan{ctx: context.Background(), root: root, maximum: 4, policy: test.policy}
			if err := scan.visit(temporary, entry, nil); !errors.Is(err, test.want) {
				t.Fatalf("pack rename error = %v, want %v", err, test.want)
			}
			// A live walk may miss this name; publication must still reject its size.
			if err := checkWorkspaceSize(context.Background(), root, 4); !errors.Is(err, ErrCloneSizeLimit) {
				t.Fatalf("strict final size error = %v, want resource limit", err)
			}
			size, err := measureWorkspaceSize(context.Background(), root, 5, workspaceSizeStrict)
			if err != nil || size != 5 {
				t.Fatalf("published pack size = %d, %v; want 5", size, err)
			}
		})
	}
}

func TestWorkspaceSizeErrorPolicies(t *testing.T) {
	for _, policy := range []workspaceSizePolicy{workspaceSizeLive, workspaceSizeStrict} {
		for _, test := range []struct {
			name  string
			cause error
			walk  bool
			root  bool
		}{
			{name: "vanished entry info", cause: fs.ErrNotExist},
			{name: "vanished child directory", cause: fs.ErrNotExist, walk: true},
			{name: "permission info", cause: fs.ErrPermission},
			{name: "permission walk", cause: fs.ErrPermission, walk: true},
			{name: "io error", cause: syscall.EIO},
			{name: "not a directory", cause: syscall.ENOTDIR},
			{name: "missing root", cause: fs.ErrNotExist, walk: true, root: true},
		} {
			name := "strict/" + test.name
			if policy == workspaceSizeLive {
				name = "live/" + test.name
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "child")
				if test.root {
					path = root
				}
				cause := &fs.PathError{Op: "lstat", Path: path, Err: test.cause}
				entry := workspaceInfoEntry{info: func() (fs.FileInfo, error) { return nil, cause }}
				scan := workspaceSizeScan{ctx: context.Background(), root: root, maximum: 100, policy: policy}
				var err error
				if test.walk {
					err = scan.visit(path, nil, cause)
				} else {
					err = scan.visit(path, entry, nil)
				}
				want := test.cause
				if policy == workspaceSizeLive && !test.root && errors.Is(want, fs.ErrNotExist) {
					want = nil
				}
				if !errors.Is(err, want) {
					t.Fatalf("scan error = %v, want %v", err, want)
				}
			})
		}
	}
}

func TestWorkspaceSizeDoesNotHideRootRemoval(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "removed"
		if replace {
			name = "replaced with file"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(root, root+"-removed"); err != nil {
				t.Fatal(err)
			}
			want := fs.ErrNotExist
			if replace {
				if err := os.WriteFile(root, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
				want = syscall.ENOTDIR
			}
			scan := workspaceSizeScan{ctx: context.Background(), root: root, maximum: 100, policy: workspaceSizeLive}
			err := scan.visit(filepath.Join(root, "child"), nil, &fs.PathError{Op: "lstat", Path: "child", Err: fs.ErrNotExist})
			if !errors.Is(err, want) {
				t.Fatalf("missing child after root removal = %v, want %v", err, want)
			}
		})
	}
}

func TestMeasureWorkspaceSize(t *testing.T) {
	for _, policy := range []workspaceSizePolicy{workspaceSizeLive, workspaceSizeStrict} {
		for _, test := range []struct {
			name    string
			maximum int64
			want    error
			cancel  bool
		}{
			{name: "exact limit", maximum: 9},
			{name: "below limit", maximum: 10},
			{name: "over limit", maximum: 8, want: ErrCloneSizeLimit},
			{name: "canceled", maximum: 10, want: context.Canceled, cancel: true},
		} {
			t.Run(test.name+"/"+map[workspaceSizePolicy]string{workspaceSizeLive: "live", workspaceSizeStrict: "strict"}[policy], func(t *testing.T) {
				root := t.TempDir()
				if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
					t.Fatal(err)
				}
				for path, content := range map[string]string{"first": "12345", filepath.Join("nested", "second"): "6789"} {
					if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if test.cancel {
					cancel()
				}
				size, err := measureWorkspaceSize(ctx, root, test.maximum, policy)
				if !errors.Is(err, test.want) || (err == nil && size != 9) {
					t.Fatalf("workspace size = %d, %v; want error %v and successful size 9", size, err, test.want)
				}
			})
		}
	}
}

func TestWorkspaceMonitorRejectsMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := monitorWorkspaceSize(context.Background(), root, 100, cancel)
	if !errors.Is(err, fs.ErrNotExist) || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("missing root monitor = %v, clone context = %v", err, ctx.Err())
	}
}
