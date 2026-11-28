package archtest

// Module is the module path of the service.
const Module = "github.com/techorionai/constellation-email"

// Layer is the import rule of one layer that has an allow list. A package of the
// layer can import only the standard library (except net/smtp), the own
// packages in Own, and the modules in Modules. The go list check also allows
// the modules in Transitive of the layer. Only the app layer and the handlers have such modules.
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
	// Transitive are the modules that only the go list check allows, because
	// they are dependencies of the modules in Modules. It is empty for the
	// domain and the ports. These 2 layers import the standard library and the
	// own packages only.
	Transitive []string
}

// A person adds a module to this file only if the module is not a provider SDK
// and not a mail library. The reviewer of the change checks this. A module that
// is a provider SDK gets an adapter instead, and its prefix goes in Forbidden.

// appTransitive are the modules that the modules of the application layer
// import. They are the modules that "go list -deps ./internal/app/..." shows,
// and they are no provider SDKs. Each entry is one module path, with no wider
// prefix. A new entry needs a reason in its comment.
var appTransitive = []string{
	// Prometheus client and helpers (the platform-go metrics exporter).
	"github.com/beorn7/perks",
	"github.com/cespare/xxhash/v2",
	"github.com/prometheus/client_golang",
	"github.com/prometheus/client_model",
	"github.com/prometheus/common",
	"github.com/prometheus/otlptranslator",
	"github.com/prometheus/procfs",
	// Helpers of the OTLP exporters.
	"github.com/cenkalti/backoff/v5",
	"github.com/go-logr/logr",
	"github.com/go-logr/stdr",
	"github.com/grpc-ecosystem/grpc-gateway/v2",
	"github.com/munnerz/goautoneg",
	// OpenTelemetry modules that are not under go.opentelemetry.io/otel.
	"go.opentelemetry.io/auto/sdk",
	"go.opentelemetry.io/contrib/bridges/otelslog",
	"go.opentelemetry.io/contrib/bridges/prometheus",
	"go.opentelemetry.io/contrib/exporters/autoexport",
	"go.opentelemetry.io/contrib/instrumentation/runtime",
	"go.opentelemetry.io/proto/otlp",
	// gRPC and protobuf (the OTLP gRPC exporters use them).
	"golang.org/x/net",
	"golang.org/x/sys",
	"golang.org/x/text",
	"google.golang.org/genproto/googleapis/api",
	"google.golang.org/genproto/googleapis/rpc",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

// The 4 layers that have an allow list.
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
		Transitive: appTransitive,
	}
)

// Handlers imports what the app layer imports, and the generated server code.
// The handlers are a primary adapter. They call the application layer. The own
// packages internal/adapters and internal/services are not in the list.
var Handlers = Layer{
	Name:     "handlers",
	Patterns: []string{"./internal/handlers/..."},
	Own:      []string{"internal/domain", "internal/common", "internal/ports", "internal/app", "internal/handlers"},
	Modules: []string{
		"github.com/techorionai/constellation-platform-go",
		"go.opentelemetry.io/otel",
		"github.com/google/uuid",
		"github.com/oapi-codegen/runtime",
		"gopkg.in/yaml.v3",
	},
	Transitive: append(append([]string{}, appTransitive...),
		// The oapi-codegen runtime imports this module.
		"github.com/apapsch/go-jsonmerge",
	),
}

// Layers are the layers that have an allow list.
var Layers = []Layer{Domain, Ports, App, Handlers}

// HandlersPatterns are the package patterns of the handlers.
var HandlersPatterns = Handlers.Patterns

// HandlersDeny are the own packages that the handlers do not import. They are
// also not in the allow list. The deny entries stay as extra information.
var HandlersDeny = []string{"internal/adapters"}
