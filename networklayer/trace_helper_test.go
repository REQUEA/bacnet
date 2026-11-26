package networklayer_test

import (
	"fmt"
	"os"

	"github.com/REQUEA/bacnet/logger"
)

type stderrLogger struct{}

func (stderrLogger) Info(a ...interface{}) { fmt.Fprintln(os.Stderr, a...) }
func (stderrLogger) Error(a ...interface{}) {
	fmt.Fprintln(os.Stderr, append([]interface{}{"ERR"}, a...)...)
}
func (stderrLogger) Trace(a ...interface{})           { fmt.Fprintln(os.Stderr, a...) }
func (stderrLogger) Infof(f string, a ...interface{}) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
func (stderrLogger) Errorf(f string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "ERR "+f+"\n", a...)
}
func (stderrLogger) Tracef(f string, a ...interface{}) { fmt.Fprintf(os.Stderr, f+"\n", a...) }

func init() {
	if os.Getenv("BACNET_TRACE") != "" {
		logger.SetLogger(stderrLogger{})
	}
}
