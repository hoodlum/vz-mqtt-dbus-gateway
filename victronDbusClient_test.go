package main

// D-Bus contract tests. They run the gateway's D-Bus side against a private
// dbus-daemon and check what Venus OS consumers see: dbus-flashmq (GetItems,
// ItemsChanged), systemcalc/hub4control (GetValue, PropertiesChanged) and
// tree walkers (introspection). Without a dbus-daemon binary the tests are
// skipped, unless REQUIRE_DBUS=1 is set (CI), then they fail.

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	log "github.com/sirupsen/logrus"
)

const serviceName = "com.victronenergy.grid.cgwacs_vzTWO"

var (
	busAddress string // empty: no dbus-daemon, tests skip
	busSkip    string
	serverConn *dbus.Conn // the gateway side, owns serviceName
)

func TestMain(m *testing.M) {
	code, cleanup := setupBus()
	if code != 0 {
		os.Exit(code)
	}
	code = m.Run()
	cleanup()
	os.Exit(code)
}

// setupBus starts a private dbus-daemon and registers the gateway on it.
func setupBus() (int, func()) {
	nothing := func() {}
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		busSkip = "dbus-daemon not found"
		if os.Getenv("REQUIRE_DBUS") == "1" {
			fmt.Fprintln(os.Stderr, "REQUIRE_DBUS=1 but", busSkip)
			return 1, nothing
		}
		return 0, nothing
	}

	dir, err := os.MkdirTemp("", "vzdbus")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nothing
	}
	conf := filepath.Join(dir, "bus.conf")
	err = os.WriteFile(conf, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=`+filepath.Join(dir, "bus")+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`), 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nothing
	}

	cmd := exec.Command(daemon, "--config-file="+conf, "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting dbus-daemon:", err)
		return 1, nothing
	}
	stop := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(dir)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		stop()
		fmt.Fprintln(os.Stderr, "reading dbus-daemon address:", err)
		return 1, nothing
	}
	busAddress = strings.TrimSpace(line)

	serverConn, err = dbus.Connect(busAddress)
	if err != nil {
		stop()
		fmt.Fprintln(os.Stderr, "connecting to the private bus:", err)
		return 1, nothing
	}
	log.SetLevel(log.WarnLevel)
	publish := true
	initDbus(serverConn, &publish)

	return 0, func() {
		serverConn.Close()
		stop()
	}
}

// client returns a second connection to the private bus, like a Venus OS consumer.
func client(t *testing.T) *dbus.Conn {
	t.Helper()
	if busAddress == "" {
		t.Skip(busSkip)
	}
	c, err := dbus.Connect(busAddress)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func getItems(t *testing.T, c *dbus.Conn) map[string]map[string]dbus.Variant {
	t.Helper()
	call := c.Object(serviceName, "/").Call(busItemIface+".GetItems", 0)
	if call.Err != nil {
		t.Fatalf("GetItems on /: %v", call.Err)
	}
	if sig := dbus.SignatureOf(call.Body[0]).String(); sig != "a{sa{sv}}" {
		t.Fatalf("GetItems signature = %s, want a{sa{sv}}", sig)
	}
	var items map[string]map[string]dbus.Variant
	if err := call.Store(&items); err != nil {
		t.Fatal(err)
	}
	return items
}

func getValue(t *testing.T, c *dbus.Conn, path string) dbus.Variant {
	t.Helper()
	var v dbus.Variant
	if err := c.Object(serviceName, dbus.ObjectPath(path)).Call(busItemIface+".GetValue", 0).Store(&v); err != nil {
		t.Fatalf("GetValue %s: %v", path, err)
	}
	return v
}

func getText(t *testing.T, c *dbus.Conn, path string) string {
	t.Helper()
	var s string
	if err := c.Object(serviceName, dbus.ObjectPath(path)).Call(busItemIface+".GetText", 0).Store(&s); err != nil {
		t.Fatalf("GetText %s: %v", path, err)
	}
	return s
}

func isInvalid(v dbus.Variant) bool {
	a, ok := v.Value().([]int32)
	return ok && len(a) == 0 && v.Signature().String() == "ai"
}

func allPaths() []dbus.ObjectPath {
	return append(append([]dbus.ObjectPath{}, basicPaths...), updatingPaths...)
}

var testData = SmartMeterData{ActualPower: 601, GridIn: 3_000_000, GridOut: 1_500_000}

func TestGetItemsHasAllPaths(t *testing.T) {
	c := client(t)
	pushSmartmeterData(serverConn, testData)

	items := getItems(t, c)
	if len(items) != len(allPaths()) {
		t.Errorf("GetItems returned %d paths, want %d", len(items), len(allPaths()))
	}
	for _, p := range allPaths() {
		it, ok := items[string(p)]
		if !ok {
			t.Errorf("GetItems misses %s", p)
			continue
		}
		if _, ok := it["Value"]; !ok {
			t.Errorf("%s has no Value", p)
		}
		if _, ok := it["Text"].Value().(string); !ok {
			t.Errorf("%s: Text is %v, want a string", p, it["Text"])
		}
	}

	want := map[string]interface{}{
		"/DeviceInstance": int32(30),
		"/ProductId":      int32(45058),
		"/NrOfPhases":     int32(3),
		"/Connected":      int32(1),
		"/Ac/Power":       float64(601),
	}
	for p, w := range want {
		if got := items[p]["Value"].Value(); got != w {
			t.Errorf("GetItems %s = %v (%T), want %v (%T)", p, got, got, w, w)
		}
	}
}

func TestRootGetValue(t *testing.T) {
	c := client(t)
	v := getValue(t, c, "/")
	m, ok := v.Value().(map[string]dbus.Variant)
	if !ok {
		t.Fatalf("GetValue on / = %T, want a{sv}", v.Value())
	}
	if len(m) != len(allPaths()) {
		t.Errorf("GetValue on / has %d entries, want %d", len(m), len(allPaths()))
	}
	if got := m["DeviceInstance"].Value(); got != int32(30) {
		t.Errorf("GetValue on / [DeviceInstance] = %v, want 30", got)
	}
}

func TestPushSmartmeterData(t *testing.T) {
	c := client(t)
	if err := c.AddMatchSignal(dbus.WithMatchInterface(busItemIface)); err != nil {
		t.Fatal(err)
	}
	signals := make(chan *dbus.Signal, 100)
	c.Signal(signals)

	pushSmartmeterData(serverConn, testData)

	itemsChanged, propertiesChanged := 0, 0
	timeout := time.After(500 * time.Millisecond)
collect:
	for {
		select {
		case s := <-signals:
			switch s.Name {
			case busItemIface + ".ItemsChanged":
				itemsChanged++
				if s.Path != "/" {
					t.Errorf("ItemsChanged on %s, want /", s.Path)
				}
				changes, ok := s.Body[0].(map[string]map[string]dbus.Variant)
				if !ok {
					t.Fatalf("ItemsChanged body is %T, want a{sa{sv}}", s.Body[0])
				}
				if len(changes) != len(updatingPaths) {
					t.Errorf("ItemsChanged has %d paths, want %d", len(changes), len(updatingPaths))
				}
			case busItemIface + ".PropertiesChanged":
				propertiesChanged++
			}
		case <-timeout:
			break collect
		}
	}
	if itemsChanged != 1 {
		t.Errorf("got %d ItemsChanged signals, want exactly 1", itemsChanged)
	}
	if propertiesChanged != len(updatingPaths) {
		t.Errorf("got %d PropertiesChanged signals, want %d", propertiesChanged, len(updatingPaths))
	}

	if got := getValue(t, c, "/Ac/Power").Value(); got != float64(601) {
		t.Errorf("/Ac/Power = %v, want 601", got)
	}
	if got := getText(t, c, "/Ac/Power"); got != "601.00W" {
		t.Errorf("/Ac/Power text = %q, want 601.00W", got)
	}
	for _, l := range []string{"L1", "L2", "L3"} {
		got, _ := getValue(t, c, "/Ac/"+l+"/Power").Value().(float64)
		if math.Abs(got-601.0/3) > 1e-9 {
			t.Errorf("/Ac/%s/Power = %v, want %v (float division)", l, got, 601.0/3)
		}
	}
	if got := getValue(t, c, "/Ac/Energy/Forward").Value(); got != float64(3000) {
		t.Errorf("/Ac/Energy/Forward = %v, want 3000 kWh", got)
	}
}

func TestInvalidateData(t *testing.T) {
	c := client(t)
	pushSmartmeterData(serverConn, testData)
	invalidateData(serverConn)
	t.Cleanup(func() { pushSmartmeterData(serverConn, testData) })

	items := getItems(t, c)
	for _, p := range updatingPaths {
		if v := getValue(t, c, string(p)); !isInvalid(v) {
			t.Errorf("GetValue %s after invalidation = %v, want an empty int32 array", p, v)
		}
		if s := getText(t, c, string(p)); s != "---" {
			t.Errorf("GetText %s after invalidation = %q, want ---", p, s)
		}
		if !isInvalid(items[string(p)]["Value"]) || items[string(p)]["Text"].Value() != "---" {
			t.Errorf("GetItems %s after invalidation = %v", p, items[string(p)])
		}
	}
	// static paths stay valid
	if got := getValue(t, c, "/DeviceInstance").Value(); got != int32(30) {
		t.Errorf("/DeviceInstance after invalidation = %v, want 30", got)
	}
}

func TestSetValueIsRefused(t *testing.T) {
	c := client(t)
	var r int32
	err := c.Object(serviceName, "/Ac/Power").Call(busItemIface+".SetValue", 0, dbus.MakeVariant(1.0)).Store(&r)
	if err != nil {
		t.Fatal(err)
	}
	if r != -1 {
		t.Errorf("SetValue returned %d, want -1", r)
	}
}

func TestIntrospectionTree(t *testing.T) {
	c := client(t)
	introspect := func(path string) string {
		var xml string
		err := c.Object(serviceName, dbus.ObjectPath(path)).Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml)
		if err != nil {
			t.Fatalf("Introspect %s: %v", path, err)
		}
		return xml
	}

	root := introspect("/")
	for _, want := range []string{`name="GetItems"`, `name="ItemsChanged"`, `type="a{sa{sv}}"`, `<node name="Ac"/>`, `<node name="NrOfPhases"/>`} {
		if !strings.Contains(root, want) {
			t.Errorf("introspection of / misses %s", want)
		}
	}
	if ac := introspect("/Ac"); !strings.Contains(ac, `<node name="L1"/>`) {
		t.Errorf("introspection of /Ac misses node L1")
	}
	if leaf := introspect("/Ac/Power"); !strings.Contains(leaf, `name="GetValue"`) {
		t.Errorf("introspection of /Ac/Power misses GetValue")
	}
}

// TestConcurrentAccess reads over D-Bus while the dispatcher writes. Run with
// -race: before the store had a lock, this could abort the process with
// "concurrent map read and map write" (K1).
func TestConcurrentAccess(t *testing.T) {
	c := client(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if call := c.Object(serviceName, "/").Call(busItemIface+".GetItems", 0); call.Err != nil {
					t.Error(call.Err)
					return
				}
				if call := c.Object(serviceName, "/Ac/Power").Call(busItemIface+".GetValue", 0); call.Err != nil {
					t.Error(call.Err)
					return
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		d := testData
		d.ActualPower = int32(i)
		pushSmartmeterData(serverConn, d)
		if i%50 == 0 {
			invalidateData(serverConn)
		}
	}
	close(stop)
	wg.Wait()
	pushSmartmeterData(serverConn, testData)
}
