package engine

// Version is the response of GET /version.
type Version struct {
	Version       string `json:"Version"`
	APIVersion    string `json:"ApiVersion"`
	MinAPIVersion string `json:"MinAPIVersion"`
	Os            string `json:"Os"`
	Arch          string `json:"Arch"`
	KernelVersion string `json:"KernelVersion"`
}

// Info is the subset of GET /info the backend relies on.
type Info struct {
	ID              string   `json:"ID"`
	Name            string   `json:"Name"`
	ServerVersion   string   `json:"ServerVersion"`
	Driver          string   `json:"Driver"`
	CgroupDriver    string   `json:"CgroupDriver"`
	CgroupVersion   string   `json:"CgroupVersion"`
	OperatingSystem string   `json:"OperatingSystem"`
	OSType          string   `json:"OSType"`
	Architecture    string   `json:"Architecture"`
	SecurityOptions []string `json:"SecurityOptions"`
	NCPU            int      `json:"NCPU"`
	MemTotal        int64    `json:"MemTotal"`
	DockerRootDir   string   `json:"DockerRootDir"`
	MemoryLimit     bool     `json:"MemoryLimit"`
	SwapLimit       bool     `json:"SwapLimit"`
	CPUCfsQuota     bool     `json:"CpuCfsQuota"`
	CPUShares       bool     `json:"CPUShares"`
	PidsLimit       bool     `json:"PidsLimit"`
	Warnings        []string `json:"Warnings"`
}

// ImageInspect is the subset of GET /images/{name}/json the backend uses.
type ImageInspect struct {
	ID           string   `json:"Id"`
	RepoTags     []string `json:"RepoTags"`
	RepoDigests  []string `json:"RepoDigests"`
	Architecture string   `json:"Architecture"`
	Os           string   `json:"Os"`
	Created      string   `json:"Created"`
	Config       *struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

// Labels returns the image's labels; an image without any has none.
func (i ImageInspect) Labels() map[string]string {
	if i.Config == nil {
		return nil
	}
	return i.Config.Labels
}

// VolumeCreateRequest is the body of POST /volumes/create.
type VolumeCreateRequest struct {
	Name   string            `json:"Name"`
	Driver string            `json:"Driver,omitempty"`
	Labels map[string]string `json:"Labels,omitempty"`
}

// Volume describes a named volume.
type Volume struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Mountpoint string            `json:"Mountpoint"`
	Labels     map[string]string `json:"Labels"`
	CreatedAt  string            `json:"CreatedAt"`
}

// volumeListResponse is the body of GET /volumes.
type volumeListResponse struct {
	Volumes  []Volume `json:"Volumes"`
	Warnings []string `json:"Warnings"`
}

// NetworkCreateRequest is the body of POST /networks/create.
type NetworkCreateRequest struct {
	Name     string            `json:"Name"`
	Driver   string            `json:"Driver"`
	Internal bool              `json:"Internal"`
	Labels   map[string]string `json:"Labels,omitempty"`
	Options  map[string]string `json:"Options,omitempty"`
}

// NetworkCreateResponse is the body returned by network creation.
type NetworkCreateResponse struct {
	ID      string `json:"Id"`
	Warning string `json:"Warning"`
}

// Network describes a network with its attached containers.
type Network struct {
	Name       string                     `json:"Name"`
	ID         string                     `json:"Id"`
	Driver     string                     `json:"Driver"`
	Internal   bool                       `json:"Internal"`
	Labels     map[string]string          `json:"Labels"`
	Containers map[string]NetworkEndpoint `json:"Containers"`
}

// NetworkEndpoint is one container attached to a network.
type NetworkEndpoint struct {
	Name        string `json:"Name"`
	IPv4Address string `json:"IPv4Address"`
}

// Mount is one entry of HostConfig.Mounts.
type Mount struct {
	Type          string         `json:"Type"`
	Source        string         `json:"Source,omitempty"`
	Target        string         `json:"Target"`
	ReadOnly      bool           `json:"ReadOnly,omitempty"`
	VolumeOptions *VolumeOptions `json:"VolumeOptions,omitempty"`
	BindOptions   *BindOptions   `json:"BindOptions,omitempty"`
}

// VolumeOptions tunes a volume mount.
type VolumeOptions struct {
	NoCopy bool              `json:"NoCopy,omitempty"`
	Labels map[string]string `json:"Labels,omitempty"`
}

// BindOptions tunes a bind mount.
type BindOptions struct {
	Propagation  string `json:"Propagation,omitempty"`
	NonRecursive bool   `json:"NonRecursive,omitempty"`
}

// RestartPolicy is the container restart policy. Smith never auto-restarts.
type RestartPolicy struct {
	Name string `json:"Name"`
}

// HostConfig is the subset of the daemon's HostConfig the backend sets. Every
// field that could weaken isolation is present so that the hardened builder
// sets it explicitly and tests can assert on it.
type HostConfig struct {
	Mounts          []Mount           `json:"Mounts,omitempty"`
	NetworkMode     string            `json:"NetworkMode"`
	CapAdd          []string          `json:"CapAdd"`
	CapDrop         []string          `json:"CapDrop"`
	SecurityOpt     []string          `json:"SecurityOpt"`
	Privileged      bool              `json:"Privileged"`
	ReadonlyRootfs  bool              `json:"ReadonlyRootfs"`
	Tmpfs           map[string]string `json:"Tmpfs,omitempty"`
	ShmSize         int64             `json:"ShmSize,omitempty"`
	PidsLimit       *int64            `json:"PidsLimit,omitempty"`
	Memory          int64             `json:"Memory,omitempty"`
	MemorySwap      int64             `json:"MemorySwap,omitempty"`
	CPUPeriod       int64             `json:"CpuPeriod,omitempty"`
	CPUQuota        int64             `json:"CpuQuota,omitempty"`
	CPUShares       int64             `json:"CpuShares,omitempty"`
	OomKillDisable  *bool             `json:"OomKillDisable,omitempty"`
	PidMode         string            `json:"PidMode"`
	IpcMode         string            `json:"IpcMode"`
	UsernsMode      string            `json:"UsernsMode"`
	UTSMode         string            `json:"UTSMode"`
	CgroupnsMode    string            `json:"CgroupnsMode"`
	Init            *bool             `json:"Init,omitempty"`
	AutoRemove      bool              `json:"AutoRemove"`
	PublishAllPorts bool              `json:"PublishAllPorts"`
	RestartPolicy   RestartPolicy     `json:"RestartPolicy"`
	Devices         []any             `json:"Devices"`
	PortBindings    map[string]any    `json:"PortBindings"`
	Binds           []string          `json:"Binds"`
}

// EndpointSettings attaches a container to a network at creation time.
type EndpointSettings struct {
	NetworkID string   `json:"NetworkID,omitempty"`
	Aliases   []string `json:"Aliases,omitempty"`
}

// NetworkingConfig is the container's initial network attachment.
type NetworkingConfig struct {
	EndpointsConfig map[string]*EndpointSettings `json:"EndpointsConfig"`
}

// ContainerCreateRequest is the body of POST /containers/create.
type ContainerCreateRequest struct {
	Hostname         string            `json:"Hostname,omitempty"`
	User             string            `json:"User,omitempty"`
	Env              []string          `json:"Env,omitempty"`
	Cmd              []string          `json:"Cmd,omitempty"`
	Entrypoint       []string          `json:"Entrypoint,omitempty"`
	Image            string            `json:"Image"`
	WorkingDir       string            `json:"WorkingDir,omitempty"`
	Labels           map[string]string `json:"Labels,omitempty"`
	Tty              bool              `json:"Tty"`
	OpenStdin        bool              `json:"OpenStdin"`
	StopSignal       string            `json:"StopSignal,omitempty"`
	StopTimeout      *int              `json:"StopTimeout,omitempty"`
	HostConfig       HostConfig        `json:"HostConfig"`
	NetworkingConfig *NetworkingConfig `json:"NetworkingConfig,omitempty"`
}

// ContainerCreateResponse is the body returned by container creation.
type ContainerCreateResponse struct {
	ID       string   `json:"Id"`
	Warnings []string `json:"Warnings"`
}

// ContainerState is the State object of a container inspection.
type ContainerState struct {
	Status     string `json:"Status"`
	Running    bool   `json:"Running"`
	Paused     bool   `json:"Paused"`
	Restarting bool   `json:"Restarting"`
	OOMKilled  bool   `json:"OOMKilled"`
	Dead       bool   `json:"Dead"`
	Pid        int    `json:"Pid"`
	ExitCode   int    `json:"ExitCode"`
	Error      string `json:"Error"`
	StartedAt  string `json:"StartedAt"`
	FinishedAt string `json:"FinishedAt"`
}

// ContainerConfigView is the subset of Config returned by inspection.
type ContainerConfigView struct {
	Image      string            `json:"Image"`
	User       string            `json:"User"`
	Labels     map[string]string `json:"Labels"`
	Entrypoint []string          `json:"Entrypoint"`
	Cmd        []string          `json:"Cmd"`
}

// ContainerInspect is the subset of GET /containers/{id}/json the backend
// uses.
type ContainerInspect struct {
	ID              string              `json:"Id"`
	Name            string              `json:"Name"`
	Image           string              `json:"Image"`
	Created         string              `json:"Created"`
	State           ContainerState      `json:"State"`
	Config          ContainerConfigView `json:"Config"`
	HostConfig      HostConfig          `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID string `json:"NetworkID"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// ContainerSummary is one entry of GET /containers/json.
type ContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

// ExecCreateRequest is the body of POST /containers/{id}/exec.
type ExecCreateRequest struct {
	AttachStdin  bool     `json:"AttachStdin"`
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
	Tty          bool     `json:"Tty"`
	Env          []string `json:"Env,omitempty"`
	Cmd          []string `json:"Cmd"`
	User         string   `json:"User,omitempty"`
	WorkingDir   string   `json:"WorkingDir,omitempty"`
}

// ExecCreateResponse is the body returned by exec creation.
type ExecCreateResponse struct {
	ID string `json:"Id"`
}

// ExecStartRequest is the body of POST /exec/{id}/start.
type ExecStartRequest struct {
	Detach bool `json:"Detach"`
	Tty    bool `json:"Tty"`
}

// ExecInspect is the body of GET /exec/{id}/json.
type ExecInspect struct {
	ID       string `json:"ID"`
	Running  bool   `json:"Running"`
	ExitCode *int   `json:"ExitCode"`
	Pid      int    `json:"Pid"`
}
