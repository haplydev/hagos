package phone

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Files that come with a task or a reply (--attach, and the photos of the
// phone app) go into the worktree, in .hagos/uploads/. The agent is told
// where they are. Inside the worktree it can read them without asking, and
// git does not see them.

const UploadsDir = ".hagos/uploads"

// AttachFiles copies files into dir's uploads folder and returns where they
// are now, relative to dir. A file that is not there is skipped with a
// warning: the work may have started on another machine than the file is on.
// The "! " makes the phone app show the line (see Server.run).
func AttachFiles(dir string, files []string) []string {
	var rels []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "! could not attach %s: %v\n", f, err)
			continue
		}
		rel, err := WriteUpload(dir, filepath.Base(f), data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "! could not attach %s: %v\n", f, err)
			continue
		}
		rels = append(rels, rel)
	}
	return rels
}

// WriteUpload writes data as name in dir's uploads folder, under a new name
// when that one is taken, and returns the path relative to dir.
func WriteUpload(dir, name string, data []byte) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	rel := filepath.Join(UploadsDir, name)
	for i := 2; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, rel)); err != nil {
			break
		}
		rel = filepath.Join(UploadsDir, stem+"-"+strconv.Itoa(i)+ext)
	}
	if err := git.WriteIn(dir, rel, data, 0o644); err != nil {
		return "", err
	}
	if r, err := git.Find(dir); err == nil {
		_ = r.ExcludePath(dir, ".hagos/")
	}
	return rel, nil
}

// ReadUpload reads the picture name from dir's uploads folder, and says what
// kind it is. Only pictures: the kind comes from the bytes, as in
// DecodePhotos.
func ReadUpload(dir, name string) (data []byte, typ string, err error) {
	if dir == "" || name != filepath.Base(name) || !UploadRe.MatchString(filepath.Join(UploadsDir, name)) {
		return nil, "", os.ErrNotExist
	}
	// git.ReadIn does not follow links out of the worktree.
	data, err = git.ReadIn(dir, filepath.Join(UploadsDir, name))
	if err != nil {
		return nil, "", err
	}
	typ = http.DetectContentType(data)
	if photoTypes[typ] == "" {
		return nil, "", os.ErrNotExist
	}
	return data, typ, nil
}

// HasUpload says if name is a file in dir's uploads folder. The screen asks
// this each time it is read, so it does not read the file.
func HasUpload(dir, name string) bool {
	if dir == "" {
		return false
	}
	ok := false
	_ = git.InRoot(dir, func(root *os.Root) error {
		info, err := root.Lstat(filepath.Join(UploadsDir, name))
		ok = err == nil && info.Mode().IsRegular()
		return nil
	})
	return ok
}

// Photos from the phone.

const (
	maxPhotos     = 6
	maxPhotoBytes = 12 << 20
	// MaxPhotoBody is the largest request with photos: base64 makes them a
	// third bigger.
	MaxPhotoBody = maxPhotos*maxPhotoBytes*4/3 + 1<<20
)

// Photo is one photo as the phone app sends it: base64 in the JSON, so
// the request stays JSON (see Server.Guard).
type Photo struct {
	Data string `json:"data"`
}

// photoTypes are the pictures the agents can look at.
var photoTypes = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}

// PhotoFile is a validated decoded photo ready to write to disk.
type PhotoFile struct {
	Name string
	Data []byte
}

// DecodePhotos checks the photos and names them. What a file is comes from
// its bytes, never from what the phone says.
func DecodePhotos(photos []Photo, now time.Time) ([]PhotoFile, error) {
	if len(photos) > maxPhotos {
		return nil, fmt.Errorf("at most %d photos at a time", maxPhotos)
	}
	var out []PhotoFile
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
		out = append(out, PhotoFile{Name: fmt.Sprintf("photo-%s-%d%s", now.Format("20060102-150405"), i+1, ext), Data: data})
	}
	return out, nil
}

// phonePhotoDir holds the photos of work that has not started yet. When it
// starts, --attach copies them into the worktree.
func phonePhotoDir() string { return filepath.Join(config.StateDir(), "phone-photos") }

// KeepPhotos saves photos for new work and returns their paths. Photos older
// than 30 days are removed; work does not wait in the queue that long. When
// one file fails, none is kept.
func KeepPhotos(files []PhotoFile) (paths []string, err error) {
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
	defer func() {
		if err == nil {
			return
		}
		for _, p := range paths {
			_ = os.Remove(p)
		}
		paths = nil
	}()

	for _, f := range files {
		// Two starts in the same second must not share a file.
		tmp, err := os.CreateTemp(dir, strings.TrimSuffix(f.Name, filepath.Ext(f.Name))+"-*"+filepath.Ext(f.Name))
		if err != nil {
			return paths, err
		}
		paths = append(paths, tmp.Name())

		_, err = tmp.Write(f.Data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return paths, err
		}
	}
	return paths, nil
}

// PhotoPrompt is the reply an agent gets with photos: text, and where the
// photos are. One line, as herdr takes a prompt.
func PhotoPrompt(text string, rels []string) string {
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

// photoNote is the note PhotoPrompt adds: after the text in brackets, or
// all of it.
var photoNote = regexp.MustCompile(`(?s)^(?:(.*) \()?Photos? from the phone, look at (?:it|them): ([^\s)]+(?: [^\s)]+)*)(\)?)$`)

// SplitPhotoPrompt undoes PhotoPrompt: the text you wrote, and the photos'
// names in the uploads folder. A prompt without the note, or with a path
// that is not a picture in the uploads folder, comes back as it is.
func SplitPhotoPrompt(prompt string) (text string, names []string) {
	m := photoNote.FindStringSubmatch(prompt)
	// Brackets go with text before the note, and only then.
	if m == nil || (m[1] != "") != (m[3] != "") || (m[3] == "" && strings.HasPrefix(prompt, " (")) {
		return prompt, nil
	}
	for rel := range strings.FieldsSeq(m[2]) {
		u := UploadRe.FindStringSubmatch(rel)
		if u == nil || u[0] != rel {
			return prompt, nil
		}
		names = append(names, u[1])
	}
	return m[1], names
}
