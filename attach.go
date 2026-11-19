package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Files that come with a task or a reply (--attach, and the photos of the
// phone app) go into the worktree, in .agentctl/uploads/. The agent is told
// where they are. Inside the worktree it can read them without asking, and
// git does not see them.

const uploadsDir = ".agentctl/uploads"

// attachFiles copies files into dir's uploads folder and returns where they
// are now, relative to dir. A file that is not there is skipped with a
// warning: the work may have started on another machine than the file is on.
// The "! " makes the phone app show the line (see remote.run).
func attachFiles(dir string, files []string) []string {
	var rels []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "! could not attach %s: %v\n", f, err)
			continue
		}
		rel, err := writeUpload(dir, filepath.Base(f), data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "! could not attach %s: %v\n", f, err)
			continue
		}
		rels = append(rels, rel)
	}
	return rels
}

// writeUpload writes data as name in dir's uploads folder, under a new name
// when that one is taken, and returns the path relative to dir.
func writeUpload(dir, name string, data []byte) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	rel := filepath.Join(uploadsDir, name)
	for i := 2; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, rel)); err != nil {
			break
		}
		rel = filepath.Join(uploadsDir, stem+"-"+strconv.Itoa(i)+ext)
	}
	if err := writeIn(dir, rel, data, 0o644); err != nil {
		return "", err
	}
	if r, err := findRepo(dir); err == nil {
		_ = r.ExcludePath(dir, ".agentctl/")
	}
	return rel, nil
}

// readUpload reads the picture name from dir's uploads folder, and says what
// kind it is. Only pictures: the kind comes from the bytes, as in
// decodePhotos.
func readUpload(dir, name string) (data []byte, typ string, err error) {
	if dir == "" || name != filepath.Base(name) || !uploadRe.MatchString(filepath.Join(uploadsDir, name)) {
		return nil, "", os.ErrNotExist
	}
	// readIn does not follow links out of the worktree.
	data, err = readIn(dir, filepath.Join(uploadsDir, name))
	if err != nil {
		return nil, "", err
	}
	typ = http.DetectContentType(data)
	if photoTypes[typ] == "" {
		return nil, "", os.ErrNotExist
	}
	return data, typ, nil
}

// hasUpload says if name is a file in dir's uploads folder. The screen asks
// this each time it is read, so it does not read the file.
func hasUpload(dir, name string) bool {
	if dir == "" {
		return false
	}
	ok := false
	_ = inRoot(dir, func(root *os.Root) error {
		info, err := root.Lstat(filepath.Join(uploadsDir, name))
		ok = err == nil && info.Mode().IsRegular()
		return nil
	})
	return ok
}

// attachNote is what a new agent's prompt says about the --attach files.
func (a *app) attachNote(dir string) string {
	rels := attachFiles(dir, a.o.attach)
	if len(rels) == 0 {
		return ""
	}
	return "\n\nThese files belong to the task. Look at them first: " + strings.Join(rels, ", ")
}

// Photos from the phone.

const (
	maxPhotos     = 6
	maxPhotoBytes = 12 << 20
	// maxPhotoBody is the largest request with photos: base64 makes them a
	// third bigger.
	maxPhotoBody = maxPhotos*maxPhotoBytes*4/3 + 1<<20
)

// phonePhoto is one photo as the phone app sends it: base64 in the JSON, so
// the request stays JSON (see remote.guard).
type phonePhoto struct {
	Data string `json:"data"`
}

// photoTypes are the pictures the agents can look at.
var photoTypes = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}

type photoFile struct {
	name string
	data []byte
}

// decodePhotos checks the photos and names them. What a file is comes from
// its bytes, never from what the phone says.
func decodePhotos(photos []phonePhoto, now time.Time) ([]photoFile, error) {
	if len(photos) > maxPhotos {
		return nil, fmt.Errorf("at most %d photos at a time", maxPhotos)
	}
	var out []photoFile
	for i, p := range photos {
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil || len(data) == 0 {
			return nil, errors.New("a photo did not come through; try again")
		}
		if len(data) > maxPhotoBytes {
			return nil, fmt.Errorf("a photo is too big (over %d MB)", maxPhotoBytes>>20)
		}
		ext := photoTypes[http.DetectContentType(data)]
		if ext == "" {
			return nil, errors.New("only photos work here (jpg, png, gif, webp)")
		}
		out = append(out, photoFile{fmt.Sprintf("photo-%s-%d%s", now.Format("20060102-150405"), i+1, ext), data})
	}
	return out, nil
}

// phonePhotoDir holds the photos of work that has not started yet. When it
// starts, --attach copies them into the worktree.
func phonePhotoDir() string { return filepath.Join(stateDir(), "phone-photos") }

// keepPhotos saves photos for new work and returns their paths. Photos older
// than 30 days are removed; work does not wait in the queue that long.
func keepPhotos(files []photoFile) ([]string, error) {
	dir := phonePhotoDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if old, err := os.ReadDir(dir); err == nil {
		for _, e := range old {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 30*24*time.Hour {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	var paths []string
	for _, f := range files {
		// Two starts in the same second must not share a file.
		tmp, err := os.CreateTemp(dir, strings.TrimSuffix(f.name, filepath.Ext(f.name))+"-*"+filepath.Ext(f.name))
		if err != nil {
			return nil, err
		}
		_, err = tmp.Write(f.data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		paths = append(paths, tmp.Name())
	}
	return paths, nil
}

// photoPrompt is the reply an agent gets with photos: text, and where the
// photos are. One line, as herdr takes a prompt.
func photoPrompt(text string, rels []string) string {
	if len(rels) == 0 {
		return text
	}
	what := "Photo from the phone, look at it: "
	if len(rels) > 1 {
		what = "Photos from the phone, look at them: "
	}
	what += strings.Join(rels, " ")
	if text == "" {
		return what
	}
	return text + " (" + what + ")"
}
