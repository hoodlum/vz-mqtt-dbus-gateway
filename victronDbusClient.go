package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	log "github.com/sirupsen/logrus"
)

const busItemIface = "com.victronenergy.BusItem"

// Leaf objects (one per value path), the interface of Victron's vedbus VeDbusItemExport.
const introLeaf = `
   <interface name="com.victronenergy.BusItem">
    <signal name="PropertiesChanged">
      <arg type="a{sv}" name="properties" />
    </signal>
    <method name="SetValue">
      <arg direction="in"  type="v" name="value" />
      <arg direction="out" type="i" />
    </method>
    <method name="GetText">
      <arg direction="out" type="s" />
    </method>
    <method name="GetValue">
      <arg direction="out" type="v" />
    </method>
    </interface>`

// Root object "/", the interface of Victron's vedbus VeDbusRootExport.
// dbus-flashmq (MQTT, gui-v2, VRM remote console, Node-RED, HA) discovers a
// service ONLY via GetItems on "/" and then follows ItemsChanged/PropertiesChanged.
const introRoot = `
   <interface name="com.victronenergy.BusItem">
    <signal name="ItemsChanged">
      <arg type="a{sa{sv}}" name="changes" />
    </signal>
    <method name="GetItems">
      <arg direction="out" type="a{sa{sv}}" />
    </method>
    <method name="GetValue">
      <arg direction="out" type="v" />
    </method>
    </interface>`

type objectpath string

// item is one D-Bus value with its text representation.
type item struct {
	value dbus.Variant
	text  dbus.Variant
}

// store holds all published values. It is read from godbus' method-call
// goroutines and written from the dispatcher/watchdog goroutines, so it
// must be guarded (a plain map here can panic with "concurrent map read and
// map write").
var (
	storeMu sync.RWMutex
	store   = map[objectpath]item{}
)

var basicPaths, updatingPaths []dbus.ObjectPath

var (
	invalidVariant = dbus.MakeVariant([]int32{}) // Victron convention for "no value": Value = []
	invalidText    = dbus.MakeVariant("---")     // ... and Text = "---" (like vedbus)
)

func setItem(path objectpath, value, text dbus.Variant) {
	storeMu.Lock()
	store[path] = item{value: value, text: text}
	storeMu.Unlock()
}

func getItem(path objectpath) item {
	storeMu.RLock()
	defer storeMu.RUnlock()
	it, ok := store[path]
	if !ok {
		return item{value: invalidVariant, text: invalidText}
	}
	return it
}

// ---- leaf object methods ----

func (f objectpath) GetValue() (dbus.Variant, *dbus.Error) {
	it := getItem(f)
	log.Debug("GetValue() called for ", f, " returning ", it.value)
	return it.value, nil
}

func (f objectpath) GetText() (string, *dbus.Error) {
	it := getItem(f)
	log.Debug("GetText() called for ", f, " returning ", it.text)
	if s, ok := it.text.Value().(string); ok {
		return s, nil
	}
	return "---", nil
}

func (f objectpath) SetValue(v dbus.Variant) (int32, *dbus.Error) {
	return -1, nil // read-only meter, vedbus convention: non-zero = refused
}

// ---- root object methods ----

type rootObject struct{}

// GetItems returns {path: {"Value": v, "Text": s}} for all paths.
func (rootObject) GetItems() (map[string]map[string]dbus.Variant, *dbus.Error) {
	storeMu.RLock()
	defer storeMu.RUnlock()
	items := make(map[string]map[string]dbus.Variant, len(store))
	for p, it := range store {
		items[string(p)] = map[string]dbus.Variant{"Value": it.value, "Text": it.text}
	}
	log.Debug("GetItems() called, returning ", len(items), " items")
	return items, nil
}

// GetValue on "/" returns {relative path: value}, the legacy bulk read.
func (rootObject) GetValue() (dbus.Variant, *dbus.Error) {
	storeMu.RLock()
	defer storeMu.RUnlock()
	values := make(map[string]dbus.Variant, len(store))
	for p, it := range store {
		values[strings.TrimPrefix(string(p), "/")] = it.value
	}
	return dbus.MakeVariant(values), nil
}

// ---- setup ----

func initDbus(conn *dbus.Conn, publishStatics *bool) {

	initDbusVariants()
	registerInterfaces(conn)
	if *publishStatics {
		log.Info("DBUS: Publish static values")
		pushStaticData(conn)
	}
}

func registerInterfaces(conn *dbus.Conn) {

	if conn == nil {
		return
	}

	// Export all objects BEFORE requesting the name: as soon as the name
	// appears, dbus-flashmq/systemcalc call GetItems/GetValue and must not
	// hit "NoSuchObject".
	allPaths := append(append([]dbus.ObjectPath{}, basicPaths...), updatingPaths...)
	for i, s := range allPaths {
		log.Debug("Registering dbus path #", i, ": ", s)
		if err := conn.Export(objectpath(s), s, busItemIface); err != nil {
			log.Warn("Failed to register BusItem interface: ", s, ": ", err)
		}
	}
	if err := conn.Export(rootObject{}, "/", busItemIface); err != nil {
		log.Warn("Failed to register root BusItem interface: ", err)
	}
	exportIntrospection(conn, allPaths)

	// Some of the victron stuff requires it be called grid.cgwacs... using the only known valid value (from the simulator)
	// This can _probably_ be changed as long as it matches com.victronenergy.grid.cgwacs_*
	reply, err := conn.RequestName("com.victronenergy.grid.cgwacs_vzTWO",
		dbus.NameFlagDoNotQueue)
	if err != nil {
		log.Panic("Something went horribly wrong in the dbus connection")
		panic(err)
	}

	if reply != dbus.RequestNameReplyPrimaryOwner {
		log.Panic("name cgwacs_* already taken on dbus.")
		os.Exit(1)
	}

	log.Infof("DBUS: Names = %v \n", conn.Names())
}

// exportIntrospection makes the whole tree browsable ("/", "/Ac", "/Ac/L1", leaves),
// like vedbus does, so tools such as dbus-spy and `dbus -y <svc>` can walk it.
func exportIntrospection(conn *dbus.Conn, leaves []dbus.ObjectPath) {
	children := map[string]map[string]bool{"/": {}}
	isLeaf := map[string]bool{}
	for _, l := range leaves {
		isLeaf[string(l)] = true
		parts := strings.Split(strings.TrimPrefix(string(l), "/"), "/")
		parent := "/"
		for _, p := range parts {
			if children[parent] == nil {
				children[parent] = map[string]bool{}
			}
			children[parent][p] = true
			if parent == "/" {
				parent = "/" + p
			} else {
				parent = parent + "/" + p
			}
		}
	}

	nodes := map[string]bool{"/": true}
	for n := range children {
		nodes[n] = true
	}
	for l := range isLeaf {
		nodes[l] = true
	}

	for n := range nodes {
		var b strings.Builder
		b.WriteString("<node>")
		if n == "/" {
			b.WriteString(introRoot)
		} else if isLeaf[n] {
			b.WriteString(introLeaf)
		}
		b.WriteString(introspect.IntrospectDataString)
		names := make([]string, 0, len(children[n]))
		for c := range children[n] {
			names = append(names, c)
		}
		sort.Strings(names)
		for _, c := range names {
			b.WriteString(`<node name="` + c + `"/>`)
		}
		b.WriteString("</node>")
		if err := conn.Export(introspect.Introspectable(b.String()), dbus.ObjectPath(n), "org.freedesktop.DBus.Introspectable"); err != nil {
			log.Warn("Failed to register Introspectable interface: ", n, ": ", err)
		}
	}
}

func setStatic(path objectpath, value interface{}, text string) {
	setItem(path, dbus.MakeVariant(value), dbus.MakeVariant(text))
}

func initDbusVariants() {

	// Need to implement following paths:
	// https://github.com/victronenergy/venus/wiki/dbus#grid-meter
	setStatic("/Connected", int32(1), "1")
	setStatic("/CustomName", "Grid meter", "Grid meter")
	setStatic("/DeviceInstance", int32(30), "30")
	setStatic("/DeviceType", int32(71), "71")
	setStatic("/ErrorCode", int32(0), "0")
	setStatic("/FirmwareVersion", int32(2), "2")
	setStatic("/Mgmt/Connection", "/dev/ttyUSB2", "/dev/ttyUSB2")
	setStatic("/Mgmt/ProcessName", "/opt/color-control/dbus-cgwacs/dbus-cgwacs", "/opt/color-control/dbus-cgwacs/dbus-cgwacs")
	setStatic("/Mgmt/ProcessVersion", version, version)
	setStatic("/NrOfPhases", int32(3), "3") // used by gui-v2 for the phase count of grid meters
	setStatic("/Position", int32(0), "0")
	setStatic("/ProductId", int32(45058), "45058")
	setStatic("/ProductName", "Grid meter", "Grid meter")
	setStatic("/Serial", "BP98305081235", "BP98305081235")

	basicPaths = []dbus.ObjectPath{
		"/Connected",
		"/CustomName",
		"/DeviceInstance",
		"/DeviceType",
		"/ErrorCode",
		"/FirmwareVersion",
		"/Mgmt/Connection",
		"/Mgmt/ProcessName",
		"/Mgmt/ProcessVersion",
		"/NrOfPhases",
		"/Position",
		"/ProductId",
		"/ProductName",
		"/Serial",
	}

	updatingPaths = []dbus.ObjectPath{
		"/Ac/Power",
		"/Ac/L1/Power",
		"/Ac/L2/Power",
		"/Ac/L3/Power",
		"/Ac/L1/Voltage",
		"/Ac/L2/Voltage",
		"/Ac/L3/Voltage",
		"/Ac/L1/Current",
		"/Ac/L2/Current",
		"/Ac/L3/Current",
		"/Ac/Energy/Forward",
		"/Ac/L1/Energy/Forward",
		"/Ac/L2/Energy/Forward",
		"/Ac/L3/Energy/Forward",
		"/Ac/Energy/Reverse",
		"/Ac/L1/Energy/Reverse",
		"/Ac/L2/Energy/Reverse",
		"/Ac/L3/Energy/Reverse",
		"/Ac/Frequency",
	}

	// dynamic values start invalid until the first MQTT message arrives
	for _, s := range updatingPaths {
		setItem(objectpath(s), invalidVariant, invalidText)
	}
}

// batch collects changes and emits them once: one ItemsChanged on "/" (for
// dbus-flashmq and new vedbus clients) plus one PropertiesChanged per path
// (for older clients such as velib_python's dbusmonitor).
type batch map[string]map[string]dbus.Variant

func (b batch) set(path string, value, text dbus.Variant) {
	setItem(objectpath(path), value, text)
	b[path] = map[string]dbus.Variant{"Value": value, "Text": text}
}

func (b batch) setFloat(path string, value float64, unit string) {
	b.set(path, dbus.MakeVariant(value), dbus.MakeVariant(fmt.Sprintf("%.2f", value)+unit))
}

func (b batch) emit(conn *dbus.Conn) {
	if conn == nil || len(b) == 0 {
		return
	}
	if err := conn.Emit("/", busItemIface+".ItemsChanged", map[string]map[string]dbus.Variant(b)); err != nil {
		log.Debug("Failed to emit ItemsChanged: ", err)
	}
	for path, props := range b {
		if err := conn.Emit(dbus.ObjectPath(path), busItemIface+".PropertiesChanged", props); err != nil {
			log.Debug("Failed to emit PropertiesChanged for ", path, ": ", err)
		}
	}
}

func pushSmartmeterData(conn *dbus.Conn, data SmartMeterData) {

	const defaultVoltage = 230.0
	power := float64(data.ActualPower)
	splittedPower := power / 3                       // split to 3 lines (float, no integer truncation)
	splittedEnergyGridIn := data.GridIn / 3 / 1000   // Wh to kWh and split to 3 lines
	splittedEnergyGridOut := data.GridOut / 3 / 1000 // Wh to kWh and split to 3 lines

	b := batch{}
	b.setFloat("/Ac/Power", power, "W")
	b.setFloat("/Ac/L1/Power", splittedPower, "W")
	b.setFloat("/Ac/L2/Power", splittedPower, "W")
	b.setFloat("/Ac/L3/Power", splittedPower, "W")

	b.setFloat("/Ac/Energy/Forward", data.GridIn/1000, "kWh")
	b.setFloat("/Ac/Energy/Reverse", data.GridOut/1000, "kWh")

	b.setFloat("/Ac/L1/Current", splittedPower/defaultVoltage, "A")
	b.setFloat("/Ac/L2/Current", splittedPower/defaultVoltage, "A")
	b.setFloat("/Ac/L3/Current", splittedPower/defaultVoltage, "A")

	b.setFloat("/Ac/L1/Voltage", defaultVoltage, "V")
	b.setFloat("/Ac/L2/Voltage", defaultVoltage, "V")
	b.setFloat("/Ac/L3/Voltage", defaultVoltage, "V")

	b.setFloat("/Ac/L1/Energy/Forward", splittedEnergyGridIn, "kWh")
	b.setFloat("/Ac/L2/Energy/Forward", splittedEnergyGridIn, "kWh")
	b.setFloat("/Ac/L3/Energy/Forward", splittedEnergyGridIn, "kWh")

	b.setFloat("/Ac/L1/Energy/Reverse", splittedEnergyGridOut, "kWh")
	b.setFloat("/Ac/L2/Energy/Reverse", splittedEnergyGridOut, "kWh")
	b.setFloat("/Ac/L3/Energy/Reverse", splittedEnergyGridOut, "kWh")

	b.setFloat("/Ac/Frequency", 50.0, "Hz")

	b.emit(conn)
}

func pushStaticData(conn *dbus.Conn) {
	b := batch{}
	for _, s := range basicPaths {
		it := getItem(objectpath(s))
		b.set(string(s), it.value, it.text)
	}
	b.emit(conn)
}

func invalidateData(conn *dbus.Conn) {
	log.Info("DBUS: Invalidating data")

	// update the store too, so GetValue/GetItems also report "invalid"
	b := batch{}
	for _, path := range updatingPaths {
		b.set(string(path), invalidVariant, invalidText)
	}
	b.emit(conn)
}
