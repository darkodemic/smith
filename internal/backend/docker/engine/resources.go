package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// ImageInspect returns image metadata; a missing image is not_found.
func (c *Client) ImageInspect(ctx context.Context, ref string) (ImageInspect, error) {
	var out ImageInspect
	err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, &out, true)
	return out, err
}

// ImageRemove deletes an image tag. It never forces removal of images that
// still back containers. With prune the daemon also deletes the parents the
// removal leaves without a tag; without it the parents are not looked at,
// which matters because Docker 29 with the containerd image store can
// record a cycle of parents after loading an image it already had, and
// then never finishes a pruning delete (the reference host, 2026-10-22).
func (c *Client) ImageRemove(ctx context.Context, ref string, prune bool) error {
	noprune := "1"
	if prune {
		noprune = "0"
	}
	return c.do(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref), url.Values{"noprune": {noprune}}, nil, nil, true)
}

// BuildProgress is one JSON message of the build stream.
type BuildProgress struct {
	Stream      string `json:"stream"`
	Error       string `json:"error"`
	ErrorDetail *struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
	Aux *struct {
		ID string `json:"ID"`
	} `json:"aux"`
}

// ImageSummary is one entry of the image list.
type ImageSummary struct {
	ID       string            `json:"Id"`
	RepoTags []string          `json:"RepoTags"`
	Labels   map[string]string `json:"Labels"`
	Created  int64             `json:"Created"`
	Size     int64             `json:"Size"`
}

// ImageList lists images whose labels match (an empty value matches any
// value of that label). It asks for every image: without all=1 the daemon
// hides an untagged image that another image was committed on, as an
// intermediate layer, and that is exactly the full build a refresh sits on
// (the reference host 2026-10-24: three of twelve untagged full builds were missing).
// Smith images arrive by load, so no build-cache layers hide behind the
// label filter.
func (c *Client) ImageList(ctx context.Context, labels map[string]string) ([]ImageSummary, error) {
	var out []ImageSummary
	q := filtersQuery(labels)
	q.Set("all", "1")
	err := c.do(ctx, http.MethodGet, "/images/json", q, nil, &out, true)
	return out, err
}

// ContainerCommit makes an image of a container's file system and config,
// with changes as Dockerfile instructions (LABEL, ENV and the like), under
// repo:tag. It never pauses the container: the image refresh commits one
// that was never started.
func (c *Client) ContainerCommit(ctx context.Context, id, repo, tag string, changes []string) (string, error) {
	q := url.Values{"container": {id}, "repo": {repo}, "tag": {tag}, "pause": {"false"}}
	for _, ch := range changes {
		q.Add("changes", ch)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/commit", q, nil, &out, true); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", backendErrorf("commit produced no image ID")
	}
	return out.ID, nil
}

// ImageTag points repo:tag at an image, moving the tag if it pointed
// elsewhere.
func (c *Client) ImageTag(ctx context.Context, image, repo, tag string) error {
	q := url.Values{"repo": {repo}, "tag": {tag}}
	return c.do(ctx, http.MethodPost, "/images/"+url.PathEscape(image)+"/tag", q, nil, nil, true)
}

// Build sends a tar build context and streams the build. It returns the
// image ID reported by the daemon. progress may be nil.
func (c *Client) Build(ctx context.Context, contextTar io.Reader, tag string, buildArgs map[string]string, labels map[string]string, progress func(string)) (string, error) {
	q := url.Values{
		"t":       {tag},
		"rm":      {"1"},
		"forcerm": {"1"},
		"pull":    {"0"},
	}
	if len(buildArgs) > 0 {
		data, err := json.Marshal(buildArgs)
		if err != nil {
			return "", err
		}
		q.Set("buildargs", string(data))
	}
	if len(labels) > 0 {
		data, err := json.Marshal(labels)
		if err != nil {
			return "", err
		}
		q.Set("labels", string(data))
	}
	resp, err := c.doRaw(ctx, http.MethodPost, "/build", q, contextTar, "application/x-tar", true)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	dec := json.NewDecoder(resp.Body)
	imageID := ""
	var lastLines []string
	for {
		var msg BuildProgress
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				break
			}
			return "", wrapBackend(err, "decoding build stream")
		}
		if msg.Stream != "" {
			if progress != nil {
				progress(msg.Stream)
			}
			lastLines = append(lastLines, strings.TrimSpace(msg.Stream))
			if len(lastLines) > 20 {
				lastLines = lastLines[1:]
			}
		}
		if msg.Aux != nil && msg.Aux.ID != "" {
			imageID = msg.Aux.ID
		}
		if msg.Error != "" {
			detail := msg.Error
			if msg.ErrorDetail != nil && msg.ErrorDetail.Message != "" {
				detail = msg.ErrorDetail.Message
			}
			return "", backendErrorf("image build failed: %s\n%s", detail, strings.Join(lastLines, "\n"))
		}
	}
	if imageID == "" {
		return "", backendErrorf("image build produced no image ID")
	}
	return imageID, nil
}

// VolumeCreate creates a named volume with labels.
func (c *Client) VolumeCreate(ctx context.Context, req VolumeCreateRequest) (Volume, error) {
	var out Volume
	err := c.do(ctx, http.MethodPost, "/volumes/create", nil, req, &out, true)
	return out, err
}

// VolumeInspect returns a volume; a missing volume is not_found.
func (c *Client) VolumeInspect(ctx context.Context, name string) (Volume, error) {
	var out Volume
	err := c.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil, &out, true)
	return out, err
}

// VolumeList lists volumes matching all given labels (value "" matches any).
func (c *Client) VolumeList(ctx context.Context, labels map[string]string) ([]Volume, error) {
	var out volumeListResponse
	err := c.do(ctx, http.MethodGet, "/volumes", filtersQuery(labels), nil, &out, true)
	return out.Volumes, err
}

// VolumeRemove removes a volume. It never forces.
func (c *Client) VolumeRemove(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil, true)
}

// NetworkCreate creates a network.
func (c *Client) NetworkCreate(ctx context.Context, req NetworkCreateRequest) (NetworkCreateResponse, error) {
	var out NetworkCreateResponse
	err := c.do(ctx, http.MethodPost, "/networks/create", nil, req, &out, true)
	return out, err
}

// NetworkInspect returns a network with its attached containers.
func (c *Client) NetworkInspect(ctx context.Context, id string) (Network, error) {
	var out Network
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(id), nil, nil, &out, true)
	return out, err
}

// NetworkList lists networks matching all given labels.
func (c *Client) NetworkList(ctx context.Context, labels map[string]string) ([]Network, error) {
	var out []Network
	err := c.do(ctx, http.MethodGet, "/networks", filtersQuery(labels), nil, &out, true)
	return out, err
}

// NetworkRemove removes a network.
func (c *Client) NetworkRemove(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(id), nil, nil, nil, true)
}

// ContainerCreate creates a container.
func (c *Client) ContainerCreate(ctx context.Context, name string, req ContainerCreateRequest) (ContainerCreateResponse, error) {
	var out ContainerCreateResponse
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", q, req, &out, true)
	return out, err
}

// ContainerStart starts a container.
func (c *Client) ContainerStart(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil, true)
}

// ContainerStop stops a container, waiting up to timeoutSeconds before the
// daemon kills it.
func (c *Client) ContainerStop(ctx context.Context, id string, timeoutSeconds int) error {
	q := url.Values{"t": {strconv.Itoa(timeoutSeconds)}}
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", q, nil, nil, true)
}

// ContainerKill sends a signal to a container.
func (c *Client) ContainerKill(ctx context.Context, id, signal string) error {
	q := url.Values{}
	if signal != "" {
		q.Set("signal", signal)
	}
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/kill", q, nil, nil, true)
}

// ContainerRemove removes a container. Volumes are never removed here.
func (c *Client) ContainerRemove(ctx context.Context, id string, force bool) error {
	q := url.Values{"v": {"0"}}
	if force {
		q.Set("force", "1")
	}
	return c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), q, nil, nil, true)
}

// ContainerInspect returns container details.
func (c *Client) ContainerInspect(ctx context.Context, id string) (ContainerInspect, error) {
	var out ContainerInspect
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &out, true)
	return out, err
}

// ContainerList lists containers (including stopped) matching all labels.
func (c *Client) ContainerList(ctx context.Context, labels map[string]string) ([]ContainerSummary, error) {
	var out []ContainerSummary
	q := filtersQuery(labels)
	q.Set("all", "1")
	err := c.do(ctx, http.MethodGet, "/containers/json", q, nil, &out, true)
	return out, err
}

// ContainerPause freezes a container.
func (c *Client) ContainerPause(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/pause", nil, nil, nil, true)
}

// ContainerUnpause thaws a container.
func (c *Client) ContainerUnpause(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/unpause", nil, nil, nil, true)
}

// ContainerWait blocks until the container stops and returns its exit code.
func (c *Client) ContainerWait(ctx context.Context, id string) (int, error) {
	var out struct {
		StatusCode int `json:"StatusCode"`
	}
	// No default deadline: waiting is inherently long.
	resp, err := c.doRaw(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/wait", nil, nil, "", true)
	if err != nil {
		return -1, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, c.maxBody)).Decode(&out); err != nil {
		return -1, wrapBackend(err, "decoding wait response")
	}
	return out.StatusCode, nil
}

// ContainerLogs returns the combined (demultiplexed) stdout and stderr of a
// non-TTY container, bounded by limit bytes.
func (c *Client) ContainerLogs(ctx context.Context, id string, limit int64) (stdout, stderr []byte, err error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}}
	resp, err := c.doRaw(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil, "", true)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return demuxAll(io.LimitReader(resp.Body, limit))
}

func backendErrorf(format string, args ...any) error {
	return newBackendError(fmt.Sprintf(format, args...))
}

// ContainerArchive streams a path inside a container as a tar archive. It
// works on a created container that was never started, which is how Smith
// reads and writes sandbox volumes offline. The caller closes the reader.
func (c *Client) ContainerArchive(ctx context.Context, id, path string) (io.ReadCloser, error) {
	resp, err := c.doRaw(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/archive", url.Values{"path": []string{path}}, nil, "", true)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ContainerExtract uploads a tar archive into a path inside a container.
// noOverwriteDirNonDir keeps the daemon from replacing a directory with a
// file and the other way round.
func (c *Client) ContainerExtract(ctx context.Context, id, path string, archive io.Reader) error {
	q := url.Values{"path": []string{path}, "noOverwriteDirNonDir": []string{"true"}}
	resp, err := c.doRaw(ctx, http.MethodPut, "/containers/"+url.PathEscape(id)+"/archive", q, archive, "application/x-tar", true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return err
}

// StatsSample is one non-streaming resource sample of a container.
type StatsSample struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage int64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage int64 `json:"system_cpu_usage"`
		OnlineCPUs  int   `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage int64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage int64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage int64            `json:"usage"`
		Limit int64            `json:"limit"`
		Stats map[string]int64 `json:"stats"`
	} `json:"memory_stats"`
	PidsStats struct {
		Current int64 `json:"current"`
		Limit   int64 `json:"limit"`
	} `json:"pids_stats"`
}

// ContainerStats returns one sample without opening a stream.
func (c *Client) ContainerStats(ctx context.Context, id string) (StatsSample, error) {
	var out StatsSample
	q := url.Values{"stream": []string{"false"}, "one-shot": []string{"false"}}
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/stats", q, nil, &out, true)
	return out, err
}

// ImageLoad streams a `docker save` archive into the daemon and returns the
// references the daemon reports as loaded ("repo:tag", or "sha256:<id>" for
// an untagged image). The stream is not bounded by maxBody: archives are
// gigabytes and are read straight through to the daemon.
func (c *Client) ImageLoad(ctx context.Context, archive io.Reader, progress func(string)) ([]string, error) {
	resp, err := c.doRaw(ctx, http.MethodPost, "/images/load", url.Values{"quiet": {"0"}}, archive, "application/x-tar", true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	dec := json.NewDecoder(resp.Body)
	var refs []string
	for {
		var msg BuildProgress
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				break
			}
			return nil, wrapBackend(err, "decoding image load stream")
		}
		if msg.Error != "" {
			return nil, ops.New(ops.CategoryBackend, "image load failed: "+msg.Error)
		}
		line := strings.TrimSpace(msg.Stream)
		if line != "" && progress != nil {
			progress(line)
		}
		switch {
		case strings.HasPrefix(line, "Loaded image: "):
			refs = append(refs, strings.TrimPrefix(line, "Loaded image: "))
		case strings.HasPrefix(line, "Loaded image ID: "):
			refs = append(refs, strings.TrimPrefix(line, "Loaded image ID: "))
		}
	}
	if len(refs) == 0 {
		return nil, ops.New(ops.CategoryBackend, "the daemon loaded no image from the archive")
	}
	return refs, nil
}

// ImageSave returns the `docker save` stream of the given references. The
// caller closes it.
func (c *Client) ImageSave(ctx context.Context, refs []string) (io.ReadCloser, error) {
	if len(refs) == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "no image reference to save")
	}
	q := url.Values{}
	for _, r := range refs {
		q.Add("names", r)
	}
	resp, err := c.doRaw(ctx, http.MethodGet, "/images/get", q, nil, "", true)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
