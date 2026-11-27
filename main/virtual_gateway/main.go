// Command virtual_gateway runs a BACnet/IP router with a virtual network
// behind it (ASHRAE 135 Annex H). The virtual network holds simulated
// devices, each with an Analog Input whose value changes over time and is
// published with COV notifications, logged by a Trend Log and alarmed above
// 21.5 and below 18.5 °C (clients write the Recipient_List of Notification
// Class 1 to receive the alarms), and a writable
// Analog Value setpoint whose Present_Value is read from and written to the
// simulated field device.
//
// On the BACnet/IP side the devices appear as ordinary BACnet devices on
// network -vnet, reached through this router. The router is itself a device
// (-router-instance), with a Network_Port object for each of its ports.
package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/gateway"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/sirupsen/logrus"
)

type logAdapter struct{ l *logrus.Logger }

func (a *logAdapter) Info(args ...any)                  { a.l.Info(args...) }
func (a *logAdapter) Error(args ...any)                 { a.l.Error(args...) }
func (a *logAdapter) Trace(args ...any)                 { a.l.Trace(args...) }
func (a *logAdapter) Infof(format string, args ...any)  { a.l.Infof(format, args...) }
func (a *logAdapter) Errorf(format string, args ...any) { a.l.Errorf(format, args...) }
func (a *logAdapter) Tracef(format string, args ...any) { a.l.Tracef(format, args...) }

// simulatedDevice pairs a virtual device with the object it updates.
type simulatedDevice struct {
	vd    *gateway.VirtualDevice
	temp  *objectmodel.AnalogInputObject
	phase float64
}

// fieldSetpoint stands for a value held by the field device. A real gateway
// would read and write it over the field protocol.
type fieldSetpoint struct {
	mu    sync.Mutex
	value float32
}

func (f *fieldSetpoint) get() (float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.value, nil
}

func (f *fieldSetpoint) set(v float32) error {
	if v < 5 || v > 30 {
		return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			fmt.Errorf("setpoint %v outside 5..30", v))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.value = v
	return nil
}

func newDevice(instance uint32, name, model string) *objectmodel.Device {
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | instance)
	return objectmodel.NewDevice(objectmodel.NewDeviceObject(
		id, name, bacnet.DeviceStatusOperational,
		"REQUEA", 0, model, "1.0", "1.0",
		// Protocol_Services_Supported and Protocol_Object_Types_Supported
		// are filled in from the services the stack executes and the
		// objects the device holds.
		nil, nil,
		1476, bacnet.SegmentationSupportBoth,
		3000, 3, 0, 16,
	))
}

func main() {
	ipStr := flag.String("ip", "127.0.0.1", "local IP address for BACnet/IP")
	port := flag.Int("port", 47808, "UDP port")
	prefix := flag.Int("prefix", 24, "subnet prefix length (e.g. 24 for /24)")
	ipNet := flag.Int("net", 10, "network number of the BACnet/IP network")
	vNet := flag.Int("vnet", 1001, "network number of the virtual network")
	count := flag.Int("devices", 3, "number of virtual devices")
	first := flag.Uint("first-instance", 2001, "device instance of the first virtual device")
	routerInstance := flag.Uint("router-instance", 2000, "device instance of the router")
	probe := flag.Duration("probe", 0, "check that the virtual network number and device instances are free, waiting this long for an answer (0: no check)")
	flag.Parse()

	log := logrus.New()
	log.SetLevel(logrus.InfoLevel)
	logger.SetLogger(&logAdapter{log})

	// --- BACnet/IP side ---
	localIP := net.ParseIP(*ipStr).To4()
	if localIP == nil {
		log.Fatalf("invalid IP address: %s", *ipStr)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: *port})
	if err != nil {
		log.Fatalf("listen UDP :%d: %v", *port, err)
	}
	datalink := &linklayer.BACnetIPDatalink{Conn: conn}
	ipPort := linklayer.NewBACnetIPPort(localIP, *prefix, *port)
	ipPort.SetDatalink(datalink)
	datalink.AddPort(ipPort)

	// --- Router, with the BACnet/IP network on port 1 ---
	router := networklayer.NewRouterNetworkEntity()
	nlPort := networklayer.NewPort(1, *ipNet, ipPort)
	ipPort.SetNPDUHandler(nlPort)
	nlPort.SetNetworkEntity(router)
	if err := router.AddPort(nlPort); err != nil {
		log.Fatalf("add BACnet/IP port: %v", err)
	}
	// --- The router's own device, with a Network_Port per router port ---
	gw := gateway.New(router)
	gw.SetProbe(*probe)
	routerDev := newDevice(uint32(*routerInstance), "Virtual Gateway Router", "Router") //nolint:gosec
	if _, err := gw.SetRouterDevice(routerDev); err != nil {
		log.Fatalf("router device: %v", err)
	}

	// --- Virtual network on port 2, and its devices ---
	vnet, err := gw.AddVirtualNetwork(gateway.VirtualNetworkConfig{
		PortID:  2,
		Network: bacnet.NetworkNumber(*vNet), //nolint:gosec
	})
	if err != nil {
		log.Fatalf("add virtual network: %v", err)
	}

	devices := make([]*simulatedDevice, 0, *count)
	for i := range *count {
		instance := uint32(*first) + uint32(i) //nolint:gosec
		name := fmt.Sprintf("Virtual Sensor %d", instance)
		vd, err := vnet.AddDevice(gateway.VirtualDeviceConfig{
			Device:       newDevice(instance, name, "Virtual sensor"),
			EnableCOV:    true,
			EnableEvents: true,
		})
		if err != nil {
			log.Fatalf("add virtual device %d: %v", instance, err)
		}
		// Alarms of the device: a Notification Class whose Recipient_List
		// clients write, and a high and low limit on the temperature.
		alarms := objectmodel.NewNotificationClass(1, "Alarms", [3]uint8{100, 100, 200}, [3]bool{true, true, false})
		if err := vd.AddObject(alarms); err != nil {
			log.Fatalf("add object to device %d: %v", instance, err)
		}
		temp := objectmodel.NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
		temp.SetPresentValue(20)
		if err := objectmodel.EnableIntrinsicReporting(temp, objectmodel.EventConfig{
			NotificationClass: 1, EventEnable: [3]bool{true, true, true}, NotifyType: bacnet.NotifyAlarm,
			HighLimit: 21.5, LowLimit: 18.5, Deadband: 0.3, HighLimitEnable: true, LowLimitEnable: true,
		}); err != nil {
			log.Fatalf("alarms of device %d: %v", instance, err)
		}
		if err := vd.AddObject(temp); err != nil {
			log.Fatalf("add object to device %d: %v", instance, err)
		}
		// Setpoint whose Present_Value lives in the field device: every
		// read calls get, every write calls set.
		field := &fieldSetpoint{value: 21}
		sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
		if err := sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(field.get, field.set)); err != nil {
			log.Fatalf("setpoint of device %d: %v", instance, err)
		}
		if err := vd.AddObject(sp); err != nil {
			log.Fatalf("add object to device %d: %v", instance, err)
		}
		// Fan command: clients write it with a priority, and the field device
		// follows Present_Value.
		fan := objectmodel.NewBinaryOutputObject(1, "Fan", bacnet.BinaryInactive)
		fan.OnPresentValueChange(func() {
			log.Infof("device %d: fan %v (priority %d)", instance, fan.GetPresentValue(), fan.CurrentCommandPriority())
		})
		if err := vd.AddObject(fan); err != nil {
			log.Fatalf("add object to device %d: %v", instance, err)
		}
		// Trend Log of the temperature: a record for each change (of at least
		// COV_Increment, which clients can write), read with ReadRange.
		trend, err := objectmodel.NewTrendLog(1, "Temperature log", objectmodel.TrendLogConfig{
			BufferSize: 1000, LoggingType: bacnet.LoggingCOV,
			Object: temp, Property: bacnet.PresentValue, Enable: true,
		})
		if err != nil {
			log.Fatalf("trend log of device %d: %v", instance, err)
		}
		if err := vd.AddObject(trend); err != nil {
			log.Fatalf("add object to device %d: %v", instance, err)
		}
		devices = append(devices, &simulatedDevice{vd: vd, temp: temp, phase: float64(i)})
		log.Infof("virtual device %d (%s) at %d/%s", instance, name, *vNet, vd.Address().Mac)
	}

	// --- Start: datalink first so the I-Am messages sent by Start can be answered ---
	if err := datalink.Start(); err != nil {
		log.Fatalf("start datalink: %v", err)
	}
	if err := gw.Start(); errors.Is(err, gateway.ErrInstanceInUse) {
		log.Errorf("devices left out: %v", err) // started with the others
	} else if err != nil {
		log.Fatalf("start gateway: %v", err)
	}
	log.Infof("gateway started: BACnet/IP network %d on %s:%d, virtual network %d with %d devices",
		*ipNet, localIP, *port, *vNet, len(vnet.Devices()))

	// Simulate the field values: a slow sine wave per device, published with COV.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		start := time.Now()
		for range ticker.C {
			t := time.Since(start).Minutes()
			for _, d := range devices {
				v := 20 + 2*math.Sin(t+d.phase)
				d.temp.SetPresentValue(float32(math.Round(v*10) / 10))
				d.vd.Services().CheckAndNotifyCOV(d.temp, bacnet.PresentValue)
			}
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Info("shutting down")
	if err := conn.Close(); err != nil {
		log.Error("close connection: ", err)
	}
}
