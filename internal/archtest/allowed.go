package archtest

// Module is the module path of the service.
const Module = "github.com/techorionai/constellation-email"

// Layer is the import rule of one layer that has an allow list. A package of the
// layer can import only the standard library (except net/smtp), the own
// packages in Own, and the modules in Modules. The go list check also allows
// the modules in Transitive, because they are the dependencies of the modules in
// Modules.
type Layer struct {
	Name string
	// Patterns are the package patterns of the layer.
	Patterns []string
	// Own are the own packages that the layer can import, as paths from the root
	// of the module, for example internal/domain. The match includes the
	// packages below the path.
	Own []string
	// Modules are the modules that the layer can import directly.
	Modules []string
}

// A person adds a module to this file only if the module is not a provider SDK
// and not a mail library. The reviewer of the change checks this. A module that
// is a provider SDK gets an adapter instead, and its prefix goes in Forbidden.

// Transitive are the modules that the modules of the application layer import.
// They are no provider SDKs. The list has the OpenTelemetry exporters, the
// Prometheus client, gRPC and protobuf (the OTLP exporters use them), and the
// helper modules of these.
var Transitive = []string{
	"github.com/beorn7/perks",
	"github.com/cenkalti/backoff",
	"github.com/cespare/xxhash",
	"github.com/go-logr",
	"github.com/grpc-ecosystem/grpc-gateway",
	"github.com/munnerz/goautoneg",
	"github.com/prometheus",
	"go.opentelemetry.io",
	"golang.org/x",
	"google.golang.org/genproto",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

// The 3 layers that have an allow list.
var (
	// Domain imports the standard library only, except net/smtp.
	Domain = Layer{
		Name:     "domain",
		Patterns: []string{"./internal/domain/..."},
		Own:      []string{"internal/domain"},
	}
	// Ports import the standard library, the domain, and the common packages.
	Ports = Layer{
		Name:     "ports",
		Patterns: []string{"./internal/ports/..."},
		Own:      []string{"internal/domain", "internal/common", "internal/ports"},
	}
	// App imports what the ports import, the ports, and itself. It also imports
	// platform-go, OpenTelemetry, and the UUID library.
	App = Layer{
		Name:     "app",
		Patterns: []string{"./internal/app/..."},
		Own:      []string{"internal/domain", "internal/common", "internal/ports", "internal/app"},
		Modules: []string{
			"github.com/techorionai/constellation-platform-go",
			"go.opentelemetry.io/otel",
			"github.com/google/uuid",
		},
	}
)

// Layers are the layers that have an allow list.
var Layers = []Layer{Domain, Ports, App}

// HandlersPatterns are the package patterns of the handlers. They have a deny
// list, because their dependency tree is large.
var HandlersPatterns = []string{"./internal/handlers/..."}

// HandlersDeny are the own packages that the handlers do not import.
var HandlersDeny = []string{"internal/adapters"}
