// Package support packs what somebody needs to find a fault at a site that they cannot reach: how things stand, and how
// they were during the last hours. It holds no plates, no videos and no passwords.
package support

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

// Package is a compressed archive. When a part cannot be made, that is noted in it and the others go on, because
// something is broken where it is needed.
type Package struct {
	folder   string
	at       time.Time
	gz       *gzip.Writer
	tar      *tar.Writer
	problems []string
	err      error
}

// New puts all files into one folder. They get the time without its fraction, because an archive has none: rounded up,
// the files would be from the future, and tar complains about each of them.
func New(w io.Writer, folder string, at time.Time) *Package {
	gz := gzip.NewWriter(w)
	return &Package{folder: folder, at: at.Truncate(time.Second), gz: gz, tar: tar.NewWriter(gz)}
}

// Add writes one file. What was written before an error is kept.
func (p *Package) Add(name string, write func(io.Writer) error) {
	var content bytes.Buffer
	if err := write(&content); err != nil {
		// Some errors of drivers have several lines.
		p.problems = append(p.problems, name+": "+strings.Join(strings.Fields(err.Error()), " "))
	}
	if content.Len() > 0 {
		p.store(name, content.Bytes())
	}
}

func (p *Package) store(name string, content []byte) {
	if p.err != nil {
		return
	}
	header := &tar.Header{Name: path.Join(p.folder, name), Mode: 0o600, Size: int64(len(content)), ModTime: p.at}
	if p.err = p.tar.WriteHeader(header); p.err == nil {
		_, p.err = p.tar.Write(content)
	}
}

// Problems are the parts that could not be made.
func (p *Package) Problems() []string { return p.problems }

// Close finishes the archive. It returns an error when the archive itself could not be written.
func (p *Package) Close() error {
	if len(p.problems) > 0 {
		p.store("problems.txt", []byte(strings.Join(p.problems, "\n")+"\n"))
	}
	return errors.Join(p.err, p.tar.Close(), p.gz.Close())
}
