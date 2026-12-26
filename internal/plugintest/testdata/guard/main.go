// Command guard is the plugin module of pdbq's tests. It adds _v1 to names,
// passes the tenant claim to SQL, and does what the X-Plugin header says.
package main

import (
	"fmt"

	"github.com/suprbdev/pdbcore/inflect"
	"github.com/suprbdev/pdbcore/plugin/wasm/guest"
)

func init() {
	guest.Register(guest.Plugin{
		Inflect: func(_ inflect.Kind, in inflect.Input, name string) string {
			if in.Table == "boom" {
				return ""
			}
			return name + "_v1"
		},
		BeforeRequest: func(q guest.Request) guest.Decision {
			switch q.Headers["x-plugin"] {
			case "panic":
				panic("secret of the plugin")
			case "reject":
				return guest.Decision{Reject: true, Reason: "closed", Message: "closed for today"}
			case "echo":
				return guest.Decision{Reject: true, Reason: "echo", Message: fmt.Sprintf("%s %s %v role=%s contract=%s claims=%v",
					q.Type, q.Operation, q.Targets, q.Role, q.Contract, q.Claims)}
			}
			if tenant, ok := q.Claims["tenant"]; ok {
				return guest.Decision{Settings: map[string]string{"app.tenant": tenant}}
			}
			return guest.Decision{}
		},
	})
}

func main() {}
