package register

import (
	"context"
	"fmt"
	"log/slog"
	gonet "net"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/jaypipes/ghw"
	apiv2 "github.com/metal-stack/api/go/metalstack/api/v2"
	infrav2 "github.com/metal-stack/api/go/metalstack/infra/v2"
	"github.com/metal-stack/api/go/metalstack/infra/v2/infrav2connect"
	"github.com/metal-stack/go-hal"
	"github.com/metal-stack/go-hal/pkg/api"
	"github.com/metal-stack/metal-hammer/cmd/event"
	"github.com/metal-stack/metal-hammer/cmd/network"
	"github.com/metal-stack/metal-hammer/cmd/storage"
	"github.com/metal-stack/metal-hammer/pkg/sysdisk"
	"github.com/metal-stack/metal-hammer/pkg/sysnet"
	"github.com/metal-stack/v"
	"github.com/u-root/u-root/pkg/pci"
	"github.com/vishvananda/netlink"
)

// Register the Machine
type Register struct {
	machineUUID string
	partitionID string
	client      infrav2connect.BootServiceClient
	emitter     *event.EventEmitter
	network     *network.Network
	inband      hal.InBand
	log         *slog.Logger
}

func New(log *slog.Logger, machineID, partitionID string, bootClient infrav2connect.BootServiceClient, emitter *event.EventEmitter, network *network.Network, inband hal.InBand) *Register {
	return &Register{
		machineUUID: machineID,
		partitionID: partitionID,
		client:      bootClient,
		emitter:     emitter,
		network:     network,
		inband:      inband,
		log:         log,
	}
}

// RegisterMachine register a machine at the metal-api via metal-api
func (r *Register) RegisterMachine() (*apiv2.MachineHardware, error) {
	r.emitter.Emit(apiv2.MachineProvisioningEventType_MACHINE_PROVISIONING_EVENT_TYPE_REGISTERING, "start registering")

	req, err := r.readHardwareDetails()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, err := r.client.Register(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("unable to register machine:%#v %w", req, err)
	}

	if resp == nil {
		return nil, fmt.Errorf("unable to register machine:%#v response payload is nil", req)
	}

	r.log.Info("machine registered", "response", resp)

	return req.Hardware, nil
}

// ReadHardwareDetails returns the hardware details of the machine
func (r *Register) readHardwareDetails() (*infrav2.BootServiceRegisterRequest, error) {
	err := createSyslog()
	if err != nil {
		return nil, fmt.Errorf("unable to write kernel boot message to /var/log/syslog %w", err)
	}
	memory, err := ghw.Memory()
	if err != nil {
		return nil, fmt.Errorf("unable to get system memory %w", err)
	}
	// FIXME can be replaced by runtime.NumCPU()
	cpu, err := ghw.CPU()
	if err != nil {
		return nil, fmt.Errorf("unable to get system cpu(s) %w", err)
	}
	r.log.Info("cpu", "processors", cpu.String())
	var metalCPUs []*apiv2.MetalCPU
	for _, cpu := range cpu.Processors {
		metalCPUs = append(metalCPUs, &apiv2.MetalCPU{
			Vendor:  cpu.Vendor,
			Model:   cpu.Model,
			Cores:   cpu.NumCores,
			Threads: cpu.NumThreads,
		})
	}

	// 0000:bd:00.0: DisplayVGA: NVIDIA Corporation AD102GL [RTX 6000 Ada Generation]

	gpus, err := r.detectGPUs()
	if err != nil {
		return nil, fmt.Errorf("unable to get system gpu(s) %w", err)
	}

	var metalGPUs []*apiv2.MetalGPU
	for _, g := range gpus {
		r.log.Info("found gpu", "gpu", g.String())
		metalGPUs = append(metalGPUs, &apiv2.MetalGPU{
			Vendor: g.VendorName,
			Model:  g.DeviceName,
		})
	}

	// Nics
	sysfsNics, err := sysnet.Scan(&sysnet.Options{PhysicalOnly: true})
	if err != nil {
		r.log.Warn("gathering nic infos via sysfs return error, ignoring", "error", err)
	}
	for _, n := range sysfsNics {
		r.log.Info("sysfs nic info", "name", n.Name, "nic", n)
	}

	var nics []*apiv2.MachineNic
	loFound := false
	links, err := netlink.LinkList()
	if err != nil {
		return nil, fmt.Errorf("unable to get all links %w", err)
	}
	for _, l := range links {
		attrs := l.Attrs()
		name := attrs.Name
		mac := attrs.HardwareAddr.String()
		_, err := gonet.ParseMAC(mac)

		if err != nil {
			r.log.Debug("skip interface with invalid mac", "interface", name, "mac", mac)
			continue
		}
		// check if after mac validation loopback is still present
		if name == "lo" {
			loFound = true
		}
		if name == "eth0" {
			r.network.Eth0Mac = mac
		}

		nic := &apiv2.MachineNic{
			Mac:  mac, //nolint:staticcheck
			Name: name,
		}
		r.log.Info("register", "nic", name, "mac", mac)
		nics = append(nics, nic)
	}
	// add a lo interface if not present
	// this is required to have this interface present
	// in our DCIM management to add a ip later.
	if !loFound {
		nics = append(nics, &apiv2.MachineNic{
			Mac:  "00:00:00:00:00:00", //nolint:staticcheck
			Name: "lo",
		})
	}

	// now attach neighbors, this will wait up to 2*tx-interval
	// if during this timeout not all required neighbors where found abort and reboot.
	for _, nic := range nics {
		r.log.Info("register search neighbor for", "nic", nic.Name)
		neighbors, err := r.network.Neighbors(nic.Name)
		if err != nil {
			return nil, fmt.Errorf("unable to determine neighbors of interface:%s %w", nic.Name, err)
		}
		r.log.Info("register found neighbor for", "nic", nic.Name, "neighbors", neighbors)
		nic.Neighbors = neighbors
	}

	// Disks
	sysfsDisks, err := sysdisk.Scan(&sysdisk.Options{UdevFallback: false})
	if err != nil {
		r.log.Warn("gathering disk infos via sysfs return error, ignoring", "error", err)
	}
	for _, d := range sysfsDisks {
		r.log.Info("sysfs disk info", "name", d.Name, "disk", d)
	}

	blockInfo, err := ghw.Block()
	if err != nil {
		return nil, fmt.Errorf("unable to get system block devices %w", err)
	}
	var disks []*apiv2.MachineBlockDevice
	for _, disk := range blockInfo.Disks {
		if strings.HasPrefix(disk.Name, storage.DiskPrefixToIgnore) {
			continue
		}
		size := uint64(disk.SizeBytes)
		diskName := disk.Name
		if !strings.HasPrefix(diskName, "/dev/") {
			diskName = fmt.Sprintf("/dev/%s", disk.Name)
		}
		blockDevice := &apiv2.MachineBlockDevice{
			Name: diskName,
			Size: size,
		}
		disks = append(disks, blockDevice)
	}

	hardware := &apiv2.MachineHardware{
		Memory: uint64(memory.TotalPhysicalBytes), // nolint:gosec
		Nics:   nics,
		Disks:  disks,
		Cpus:   metalCPUs,
		Gpus:   metalGPUs,
	}

	bmc, fru, err := r.readBmcDetails()
	if err != nil {
		return nil, err
	}

	board := r.inband.Board()

	b := board.BIOS
	if b == nil {
		return nil, fmt.Errorf("unable to read bios information from bmc")
	}

	request := &infrav2.BootServiceRegisterRequest{
		Uuid:      r.machineUUID,
		Partition: r.partitionID,
		Hardware:  hardware,
		Bios: &apiv2.MachineBios{
			Version: b.Version,
			Vendor:  b.Vendor,
			Date:    b.Date,
		},
		Bmc:                bmc,
		Fru:                fru,
		MetalHammerVersion: v.Version,
	}

	r.log.Info("register", "request", request)

	return request, nil
}

func (r *Register) detectGPUs() (pci.Devices, error) {
	pciReader, err := pci.NewBusReader("*")
	if err != nil {
		return nil, err
	}

	var devices pci.Devices
	if devices, err = pciReader.Read(); err != nil {
		return nil, err
	}

	devices.SetVendorDeviceName(pci.IDs)

	var result pci.Devices
	for _, device := range devices {
		// "vendor":"NVIDIA Corporation","device":"AD102GL [RTX 6000 Ada Generation]"}
		if !strings.Contains(strings.ToLower(device.VendorName), "nvidia") {
			continue
		}
		r.log.Info("add gpu", "vendor", device.VendorName, "device", device.DeviceName, "classname", device.ClassName)

		if !strings.Contains(strings.ToLower(device.ClassName), "display") {
			continue
		}
		result = append(result, device)
	}

	return result, nil
}

// save the content of kernel ring buffer to /var/log/syslog
// by calling the appropriate syscall.
// Only required if Memory is gathered by ghw.Memory()
// FIXME consider different implementation
func createSyslog() error {
	const SyslogActionReadAll = 3
	level := uintptr(SyslogActionReadAll)

	b := make([]byte, 256*1024)
	amt, _, err := syscall.Syscall(syscall.SYS_SYSLOG, level, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if err != 0 {
		return err
	}

	//nolint:gosec
	return os.WriteFile("/var/log/syslog", b[:amt], 0666)
}

func (r *Register) readBmcDetails() (*apiv2.MachineBMC, *apiv2.MachineFRU, error) {
	const defaultIPMIPort = "623"

	bmcConn := r.inband.BMCConnection()
	if !bmcConn.Present() {
		// TODO: this is for the mini-lab to work
		// this can be removed once we properly integrated metal-bmc in the lab
		var (
			fru = &apiv2.MachineFRU{
				ChassisPartNumber:   new("unknown"),
				ChassisPartSerial:   new("unknown"),
				BoardMfg:            new("unknown"),
				BoardMfgSerial:      new("unknown"),
				BoardPartNumber:     new("unknown"),
				ProductManufacturer: new("unknown"),
				ProductPartNumber:   new("unknown"),
				ProductSerial:       new("unknown"),
			}
			details = &apiv2.MachineBMC{
				Interface: "lanplus",
				Address:   "192.168.121.1:623",
				Mac:       "00:00:00:00:00:00",
				User:      "mini-lab",
				Password:  "mini-lab",
				Version:   "unknown",
			}
		)

		return details, fru, nil
	}

	r.log.Info("ipmi details from bmc")

	bmc := r.inband.Board().BMC

	if bmc == nil {
		return nil, nil, fmt.Errorf("unable to read ipmi bmc info configuration")
	}

	bmc.IP = bmc.IP + ":" + defaultIPMIPort

	// FIXME userid should be verified if available
	pw, err := bmcConn.CreateUserAndPassword(bmcConn.User(), api.AdministratorPrivilege)
	if err != nil {
		return nil, nil, fmt.Errorf("ipmi create user failed %w", err)
	}

	var (
		fru = &apiv2.MachineFRU{
			ChassisPartNumber:   &bmc.ChassisPartNumber,
			ChassisPartSerial:   &bmc.ChassisPartSerial,
			BoardMfg:            &bmc.BoardMfg,
			BoardMfgSerial:      &bmc.BoardMfgSerial,
			BoardPartNumber:     &bmc.BoardPartNumber,
			ProductManufacturer: &bmc.ProductManufacturer,
			ProductPartNumber:   &bmc.ProductPartNumber,
			ProductSerial:       &bmc.ProductSerial,
		}
		details = &apiv2.MachineBMC{
			Interface: "lanplus",
			Address:   bmc.IP,
			Mac:       bmc.MAC,
			User:      bmcConn.User().Name,
			Password:  pw,
			Version:   bmc.FirmwareRevision,
		}
	)

	return details, fru, nil
}
