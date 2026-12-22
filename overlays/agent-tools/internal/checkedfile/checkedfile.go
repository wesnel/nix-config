// Package checkedfile reads a file whose contents leave the host or the
// sandbox, such as a question sent to Codex or text pushed with a plan,
// and writes one a tool outside the sandbox makes for an agent inside it,
// checking where the file is on the path the kernel has for the file
// opened, so a link cannot lead the read or the write elsewhere.
package checkedfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"golang.org/x/sys/unix"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/guard"
)

// The reasons Read and Open refuse a file, wrapped with its path; each
// caller words its own refusal from them.
var (
	ErrNotRegular = errors.New("is not a regular file")
	ErrLinked     = errors.New("has other hard links")
	ErrCredential = errors.New("is a credential")
	ErrOutside    = errors.New("is outside every root")
	// ErrControl is Write's alone: the path it returns is printed as a
	// line of its own.
	ErrControl = errors.New("holds a control character")
)

// Read is the contents of the file at path, if OpenIn takes it from roots.
func Read(ctx context.Context, path string, roots []string) ([]byte, error) {
	f, _, err := OpenIn(ctx, path, roots)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// OpenIn opens the file at path, relative to the directory of ctx's Env or
// absolute, and returns it with the path the kernel has for it, as Open
// does, if Open takes it, it is not a credential (guard.IsCredential, in
// ctx's Env) by its name or by the opened path, and the opened path is in
// one of roots, each an absolute directory whose symlinks are resolved
// before the check. A root that is not absolute takes nothing, since an
// empty one would take every path.
func OpenIn(ctx context.Context, path string, roots []string) (*os.File, string, error) {
	abs, err := absolute(ctx, path)
	if err != nil {
		return nil, "", err
	}
	f, real, err := Open(abs)
	if err != nil {
		return nil, "", err
	}
	if err := allowed(ctx, path, abs, real, roots); err != nil {
		f.Close()
		return nil, "", err
	}
	return f, real, nil
}

// Write puts data in the file at path, taken as OpenIn takes a path to
// read, and returns the path the kernel has for it: its directory's, as
// the kernel has it for the directory opened, with the file's name. It
// checks the path first, refusing a credential (ErrCredential), a
// directory outside roots (ErrOutside) or a control character in the name
// (ErrControl) before making anything, then makes a new file, only its
// owner reading it, and refuses anything already at path, a link included,
// with an error that is os.ErrExist; a path both checks refuse gets the
// first's error.
func Write(ctx context.Context, path string, data []byte, roots []string) (string, error) {
	abs, err := absolute(ctx, path)
	if err != nil {
		return "", err
	}
	if guard.IsCredential(ctx, abs) {
		return "", fmt.Errorf("%s %w", path, ErrCredential)
	}
	// The file is made, and removed if the write fails, by name in the
	// directory opened here and checked by the path the kernel has for it,
	// so a link put at any part of abs once checked cannot lead either
	// elsewhere.
	dfd, err := unix.Open(filepath.Dir(abs), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: filepath.Dir(abs), Err: err}
	}
	d := os.NewFile(uintptr(dfd), filepath.Dir(abs))
	defer d.Close()
	dir, err := openedPath(d)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(roots, func(root string) bool { return within(dir, root) }) {
		return "", fmt.Errorf("%s %w", path, ErrOutside)
	}
	name := filepath.Base(abs)
	real := filepath.Join(dir, name)
	if strings.ContainsFunc(real, unicode.IsControl) {
		return "", fmt.Errorf("%q %w", path, ErrControl)
	}
	if guard.IsCredential(ctx, real) {
		return "", fmt.Errorf("%s %w", path, ErrCredential)
	}
	// Only a new file: one there already may be another session's, or
	// another user's that others can read, and Write runs outside the
	// sandbox, which may deny the caller that path.
	fd, err := unix.Openat(dfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: abs, Err: err}
	}
	f := os.NewFile(uintptr(fd), real)
	if afterCreate != nil {
		afterCreate()
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		// A write that fails partway, as on a full disk, removes the file
		// it made, so a retry may name the same path, or says why it could
		// not.
		if uerr := unix.Unlinkat(dfd, name, 0); uerr != nil {
			err = errors.Join(err, &os.PathError{Op: "remove", Path: real, Err: uerr})
		}
		return "", err
	}
	return real, nil
}

// afterCreate, if set, runs once Write has made its file and before it
// writes: a test's way to change the file system in between.
var afterCreate func()

// absolute is path made absolute against the directory of ctx's Env.
func absolute(ctx context.Context, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(env.From(ctx).Dir(), path)
	}
	return filepath.Abs(path)
}

// allowed is why a file named path, abs made absolute and real as the
// kernel has it, may not be read or written, or nil.
func allowed(ctx context.Context, path, abs, real string, roots []string) error {
	switch {
	case guard.IsCredential(ctx, abs) || guard.IsCredential(ctx, real):
		return fmt.Errorf("%s %w", path, ErrCredential)
	case !slices.ContainsFunc(roots, func(root string) bool { return within(real, root) }):
		return fmt.Errorf("%s %w", path, ErrOutside)
	}
	return nil
}

// within is whether path is root or under it, root's symlinks resolved. A
// root that is not absolute holds nothing.
func within(path, root string) bool {
	if !filepath.IsAbs(root) {
		return false
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// Open opens path to read, if it is a regular file, and returns it with
// the path the kernel has for the file opened, symlinks resolved. A check
// made on that path holds for what is read from the file, which a link put
// in place after the open cannot change. A FIFO is refused without waiting
// for a writer. A file with more than one hard link is refused with
// ErrLinked: that path is only one of its names, any of which may be
// anywhere on its file system.
func Open(path string) (*os.File, string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	real, err := openedPath(f)
	if err == nil {
		var info os.FileInfo
		if info, err = f.Stat(); err == nil {
			err = regularOnly(path, info)
		}
	}
	if err != nil {
		f.Close()
		return nil, "", err
	}
	return f, real, nil
}

// regularOnly is why Open refuses the file at path, or nil.
func regularOnly(path string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s %w", path, ErrNotRegular)
	case !ok || st.Nlink > 1:
		return fmt.Errorf("%s %w", path, ErrLinked)
	}
	return nil
}
