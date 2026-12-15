// SPDX-License-Identifier: AGPL-3.0-or-later

// Package dockerapi is a minimal Docker Engine API client over the local
// socket, covering only what the in-place upgrader needs.
package dockerapi

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// newestAPIVersion is the newest Docker Engine API this client was tested
// against. Engines refuse versions below their minimum (Docker 29 rejects
// anything older than 1.44), so the version is negotiated per engine.
const newestAPIVersion = "1.51"

// ErrNotFound is returned when the engine answers 404 for a container or image.
var ErrNotFound = errors.New("docker: not found")

type Client struct {
	http *http.Client

	versionMu  sync.Mutex
	apiVersion string
}

func New(socketPath string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{http: &http.Client{Transport: transport}}
}

type ContainerState struct {
	Status   string `json:"Status"`
	Running  bool   `json:"Running"`
	ExitCode int    `json:"ExitCode"`
	Health   *struct {
		Status string `json:"Status"`
	} `json:"Health"`
}

// Container keeps Config, HostConfig and the network endpoints as raw JSON so
// recreating a container carries every field the engine knows, not just the
// ones modelled here.
type Container struct {
	ID              string                     `json:"Id"`
	Name            string                     `json:"Name"`
	Image           string                     `json:"Image"`
	State           ContainerState             `json:"State"`
	Config          map[string]json.RawMessage `json:"Config"`
	HostConfig      json.RawMessage            `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c Container) ConfigImage() string {
	var image string
	_ = json.Unmarshal(c.Config["Image"], &image)
	return image
}

func (c Container) Env() []string {
	var env []string
	_ = json.Unmarshal(c.Config["Env"], &env)
	return env
}

func (c Container) HealthStatus() string {
	if c.State.Health == nil {
		return ""
	}
	return c.State.Health.Status
}

type Image struct {
	ID        string                     `json:"Id"`
	ConfigRaw map[string]json.RawMessage `json:"Config"`
	Config    struct {
		Labels map[string]string `json:"Labels"`
	} `json:"-"`
}

func (c *Client) decodeImage(raw []byte) (Image, error) {
	var image Image
	if err := json.Unmarshal(raw, &image); err != nil {
		return image, err
	}
	_ = json.Unmarshal(image.ConfigRaw["Labels"], &image.Config.Labels)
	return image, nil
}

// negotiatedVersion asks the engine for its API version once and uses the
// older of that and newestAPIVersion. A failed ping is not cached.
func (c *Client) negotiatedVersion(ctx context.Context) (string, error) {
	c.versionMu.Lock()
	defer c.versionMu.Unlock()
	if c.apiVersion != "" {
		return c.apiVersion, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker ping: %w", err)
	}
	_ = resp.Body.Close()
	c.apiVersion = olderAPIVersion(resp.Header.Get("Api-Version"), newestAPIVersion)
	return c.apiVersion, nil
}

func olderAPIVersion(engine, newest string) string {
	engineMajor, engineMinor, ok := parseAPIVersion(engine)
	if !ok {
		return newest
	}
	newestMajor, newestMinor, _ := parseAPIVersion(newest)
	if engineMajor < newestMajor || (engineMajor == newestMajor && engineMinor < newestMinor) {
		return engine
	}
	return newest
}

func parseAPIVersion(version string) (int, int, bool) {
	majorText, minorText, found := strings.Cut(strings.TrimSpace(version), ".")
	if !found {
		return 0, 0, false
	}
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(minorText)
	return major, minor, majorErr == nil && minorErr == nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	version, err := c.negotiatedVersion(ctx)
	if err != nil {
		return nil, err
	}
	target := "http://docker/v" + version + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker %s %s: %w", method, path, err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		defer resp.Body.Close()
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s %s", ErrNotFound, method, path)
		}
		return nil, fmt.Errorf("docker %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(message)))
	}
	return resp, nil
}

func (c *Client) call(ctx context.Context, method, path string, query url.Values, payload any, out any) error {
	var body io.Reader
	contentType := ""
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
		contentType = "application/json"
	}
	resp, err := c.do(ctx, method, path, query, body, contentType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) InspectContainer(ctx context.Context, name string) (Container, error) {
	var container Container
	err := c.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, nil, &container)
	container.Name = strings.TrimPrefix(container.Name, "/")
	return container, err
}

func (c *Client) InspectImage(ctx context.Context, ref string) (Image, error) {
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/images/"+ref+"/json", nil, nil, &raw); err != nil {
		return Image{}, err
	}
	return c.decodeImage(raw)
}

// PullImage pulls repo:tag and fails when the progress stream reports an
// error, which the engine sends with a 200 status.
func (c *Client) PullImage(ctx context.Context, repo, tag string) error {
	resp, err := c.do(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {repo}, "tag": {tag}}, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(resp.Body)
	for {
		var message struct {
			Error string `json:"error"`
		}
		if err := decoder.Decode(&message); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("pull %s:%s: %w", repo, tag, err)
		}
		if message.Error != "" {
			return fmt.Errorf("pull %s:%s: %s", repo, tag, message.Error)
		}
	}
}

// TagImage points repo:tag at source (an image ID or reference).
func (c *Client) TagImage(ctx context.Context, source, repo, tag string) error {
	return c.call(ctx, http.MethodPost, "/images/"+source+"/tag", url.Values{"repo": {repo}, "tag": {tag}}, nil, nil)
}

func (c *Client) StopContainer(ctx context.Context, id string, timeout time.Duration) error {
	return c.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop",
		url.Values{"t": {fmt.Sprint(int(timeout.Seconds()))}}, nil, nil)
}

func (c *Client) StartContainer(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil)
}

func (c *Client) RenameContainer(ctx context.Context, id, name string) error {
	return c.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/rename", url.Values{"name": {name}}, nil, nil)
}

func (c *Client) RemoveContainer(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"true"}}, nil, nil)
}

// CreateLike creates a container named name from the same Config, HostConfig
// and networks as template, running image instead. Values the template only
// inherited from oldImage are dropped, so the new image's own defaults (user,
// command, environment, health check, version label) take effect.
func (c *Client) CreateLike(ctx context.Context, template Container, name, image string, oldImage Image, labelOverrides map[string]string) (string, error) {
	config := withoutImageDefaults(template.Config, oldImage.ConfigRaw)
	if len(labelOverrides) > 0 {
		var labels map[string]string
		_ = json.Unmarshal(config["Labels"], &labels)
		if labels == nil {
			labels = map[string]string{}
		}
		for key, value := range labelOverrides {
			if _, present := labels[key]; present {
				labels[key] = value
			}
		}
		config["Labels"], _ = json.Marshal(labels)
	}
	imageJSON, _ := json.Marshal(image)
	config["Image"] = imageJSON
	if hostname, ok := config["Hostname"]; ok && strings.HasPrefix(template.ID, strings.Trim(string(hostname), `"`)) {
		delete(config, "Hostname")
	}

	networkNames := make([]string, 0, len(template.NetworkSettings.Networks))
	for networkName := range template.NetworkSettings.Networks {
		networkNames = append(networkNames, networkName)
	}
	payload := map[string]any{}
	for key, value := range config {
		payload[key] = value
	}
	payload["HostConfig"] = template.HostConfig
	if len(networkNames) > 0 {
		first := networkNames[0]
		payload["NetworkingConfig"] = map[string]any{
			"EndpointsConfig": map[string]any{first: endpointConfig(template, first)},
		}
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, http.MethodPost, "/containers/create", url.Values{"name": {name}}, payload, &created); err != nil {
		return "", err
	}
	for _, networkName := range networkNames[min(1, len(networkNames)):] {
		if err := c.call(ctx, http.MethodPost, "/networks/"+url.PathEscape(networkName)+"/connect", nil, map[string]any{
			"Container": created.ID, "EndpointConfig": endpointConfig(template, networkName),
		}, nil); err != nil {
			_ = c.RemoveContainer(ctx, created.ID)
			return "", err
		}
	}
	return created.ID, nil
}

var imageDefaultKeys = []string{"User", "Cmd", "Entrypoint", "WorkingDir", "Healthcheck", "ExposedPorts", "StopSignal", "Volumes", "Shell", "OnBuild"}

func withoutImageDefaults(containerConfig, imageConfig map[string]json.RawMessage) map[string]json.RawMessage {
	config := make(map[string]json.RawMessage, len(containerConfig))
	for key, value := range containerConfig {
		config[key] = value
	}
	for _, key := range imageDefaultKeys {
		if value, ok := config[key]; ok && jsonEqual(value, imageConfig[key]) {
			delete(config, key)
		}
	}
	config["Env"] = withoutInheritedEnv(config["Env"], imageConfig["Env"])
	var labels, imageLabels map[string]string
	_ = json.Unmarshal(config["Labels"], &labels)
	_ = json.Unmarshal(imageConfig["Labels"], &imageLabels)
	for key, value := range imageLabels {
		if labels[key] == value {
			delete(labels, key)
		}
	}
	labelsJSON, _ := json.Marshal(labels)
	config["Labels"] = labelsJSON
	return config
}

func withoutInheritedEnv(containerEnv, imageEnv json.RawMessage) json.RawMessage {
	var entries, inherited []string
	_ = json.Unmarshal(containerEnv, &entries)
	_ = json.Unmarshal(imageEnv, &inherited)
	kept := []string{}
	for _, entry := range entries {
		if !slices.Contains(inherited, entry) {
			kept = append(kept, entry)
		}
	}
	raw, _ := json.Marshal(kept)
	return raw
}

func jsonEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	normalizedLeft, _ := json.Marshal(left)
	normalizedRight, _ := json.Marshal(right)
	return bytes.Equal(normalizedLeft, normalizedRight)
}

func endpointConfig(template Container, networkName string) map[string]any {
	endpoint := template.NetworkSettings.Networks[networkName]
	var aliases []string
	_ = json.Unmarshal(endpoint["Aliases"], &aliases)
	kept := aliases[:0]
	for _, alias := range aliases {
		if !strings.HasPrefix(template.ID, alias) {
			kept = append(kept, alias)
		}
	}
	config := map[string]any{"Aliases": kept}
	for _, key := range []string{"IPAMConfig", "Links", "DriverOpts"} {
		if value, ok := endpoint[key]; ok && string(value) != "null" {
			config[key] = value
		}
	}
	return config
}

// Exec runs cmd in a running container, streams its stdout to stdout and
// returns its exit code; stderr is returned for error messages.
func (c *Client) Exec(ctx context.Context, id, user string, cmd []string, stdout io.Writer) (int, string, error) {
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, map[string]any{
		"Cmd": cmd, "User": user, "AttachStdout": true, "AttachStderr": true,
	}, &created); err != nil {
		return 0, "", err
	}
	resp, err := c.do(ctx, http.MethodPost, "/exec/"+created.ID+"/start", nil,
		strings.NewReader(`{"Detach":false,"Tty":false}`), "application/json")
	if err != nil {
		return 0, "", err
	}
	var stderr limitedBuffer
	demuxErr := demux(resp.Body, stdout, &stderr)
	resp.Body.Close()
	if demuxErr != nil {
		return 0, stderr.String(), demuxErr
	}
	var inspected struct {
		ExitCode int  `json:"ExitCode"`
		Running  bool `json:"Running"`
	}
	if err := c.call(ctx, http.MethodGet, "/exec/"+created.ID+"/json", nil, nil, &inspected); err != nil {
		return 0, stderr.String(), err
	}
	return inspected.ExitCode, stderr.String(), nil
}

// CopyFile writes content to dir/name inside the container.
func (c *Client) CopyFile(ctx context.Context, id, dir, name string, content io.Reader, size int64) error {
	reader, writer := io.Pipe()
	go func() {
		archive := tar.NewWriter(writer)
		err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, ModTime: time.Now()})
		if err == nil {
			_, err = io.Copy(archive, content)
		}
		if err == nil {
			err = archive.Close()
		}
		writer.CloseWithError(err)
	}()
	resp, err := c.do(ctx, http.MethodPut, "/containers/"+url.PathEscape(id)+"/archive",
		url.Values{"path": {dir}}, reader, "application/x-tar")
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// LogTail returns the last lines of a container's combined output.
func (c *Client) LogTail(ctx context.Context, id string, lines int) (string, error) {
	resp, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs",
		url.Values{"stdout": {"1"}, "stderr": {"1"}, "tail": {fmt.Sprint(lines)}}, nil, "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var combined limitedBuffer
	if err := demux(resp.Body, &combined, &combined); err != nil {
		return combined.String(), err
	}
	return combined.String(), nil
}

// demux splits the engine's multiplexed stream: an 8-byte header (stream id,
// three zero bytes, big-endian length) before every frame.
func demux(stream io.Reader, stdout, stderr io.Writer) error {
	header := make([]byte, 8)
	for {
		if _, err := io.ReadFull(stream, header); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		size := int64(binary.BigEndian.Uint32(header[4:]))
		target := stdout
		if header[0] == 2 {
			target = stderr
		}
		if _, err := io.CopyN(target, stream, size); err != nil {
			return err
		}
	}
}

type limitedBuffer struct {
	bytes.Buffer
}

const limitedBufferMax = 64 << 10

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := limitedBufferMax - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
