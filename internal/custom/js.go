package custom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/dop251/goja"

	"github.com/xprees/pocketbase-mcp/internal/dispatch"
)

// options is the first argument of mcpTool, mcpJob and mcpResource.
type options struct {
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	Scope          string  `json:"scope"`
	TimeoutSeconds float64 `json:"timeoutSeconds"`
}

type toolOptions struct {
	options
	Input       map[string]any `json:"input"`
	ReadOnly    bool           `json:"readOnly"`
	Destructive bool           `json:"destructive"`
}

type jobOptions struct {
	options
	Input       map[string]any `json:"input"`
	Destructive bool           `json:"destructive"`
}

type resourceOptions struct {
	options
	URI          string         `json:"uri"`
	MIMEType     string         `json:"mimeType"`
	CacheSeconds int            `json:"cacheSeconds"`
	CacheScope   string         `json:"cacheScope"`
	AsTool       *bool          `json:"asTool"`
	Params       map[string]any `json:"params"`
}

func (o options) def(kind Kind) *Def {
	return &Def{
		Kind: kind, Name: o.Name, Description: o.Description, Scope: o.Scope,
		Timeout: time.Duration(o.TimeoutSeconds * float64(time.Second)),
	}
}

const callName = "__mcpCall"

// BindJS adds mcpTool, mcpJob and mcpResource to a JS runtime. PocketBase calls
// it for every runtime. Only the one that loads the hook files has routerAdd,
// and only there can something be defined.
func (r *Registry) BindJS(vm *goja.Runtime) {
	define := func(function string, read func(raw []byte) (*Def, error)) {
		_ = vm.Set(function, func(call goja.FunctionCall) goja.Value {
			if err := r.defineJS(vm, call, read); err != nil {
				panic(vm.NewTypeError(function + ": " + err.Error()))
			}
			return goja.Undefined()
		})
	}
	define("mcpTool", func(raw []byte) (*Def, error) {
		var o toolOptions
		err := strict(raw, &o)
		d := o.def(KindTool)
		d.Input, d.ReadOnly, d.Destructive = o.Input, o.ReadOnly, o.Destructive
		return d, err
	})
	define("mcpJob", func(raw []byte) (*Def, error) {
		var o jobOptions
		err := strict(raw, &o)
		d := o.def(KindJob)
		d.Input, d.Destructive = o.Input, o.Destructive
		return d, err
	})
	define("mcpResource", func(raw []byte) (*Def, error) {
		var o resourceOptions
		err := strict(raw, &o)
		d := o.def(KindResource)
		d.URI, d.MIMEType, d.CacheSeconds, d.CacheScope = o.URI, o.MIMEType, o.CacheSeconds, o.CacheScope
		d.AsTool = o.AsTool == nil || *o.AsTool
		d.Input = ParamsSchema(o.Params)
		return d, err
	})
	_ = vm.Set(callName, func(call goja.FunctionCall) goja.Value { return callJS(vm, call) })
}

// ParamsSchema describes the parameters of a resource. All are required,
// because they are part of its address.
func ParamsSchema(params map[string]any) map[string]any {
	required := []string{}
	for name := range params {
		required = append(required, name)
	}
	if params == nil {
		params = map[string]any{}
	}
	return map[string]any{"type": "object", "properties": params, "required": required, "additionalProperties": false}
}

func strict(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

func (r *Registry) defineJS(vm *goja.Runtime, call goja.FunctionCall, read func([]byte) (*Def, error)) error {
	add, ok := goja.AssertFunction(vm.Get("routerAdd"))
	if !ok {
		return errors.New("use it at the top level of a .pb.js file in pb_hooks")
	}
	raw, err := json.Marshal(call.Argument(0).Export())
	if err != nil {
		return err
	}
	d, err := read(raw)
	if err != nil {
		return err
	}
	handler := call.Argument(1)
	if _, ok := goja.AssertFunction(handler); !ok {
		return errors.New("the second argument must be a function")
	}
	if err := r.Add(d); err != nil {
		return err
	}
	// PocketBase runs handlers from their source text, in another runtime. So
	// this wraps the text, not the function.
	source := "(e) => " + callName + "(e, (" + handler.String() + "))"
	_, err = add(goja.Undefined(), vm.ToValue(http.MethodPost), vm.ToValue(d.path()), vm.ToValue(source), vm.ToValue(guard))
	return err
}

// callJS runs the handler of a tool, job or resource inside its route. It stops
// a handler that runs for too long: nothing else can end an endless loop.
func callJS(vm *goja.Runtime, call goja.FunctionCall) goja.Value {
	e, ok := call.Argument(0).Export().(*core.RequestEvent)
	handler, isFunc := goja.AssertFunction(call.Argument(1))
	if !ok || !isFunc {
		panic(vm.NewTypeError("for internal use"))
	}
	in := dispatch.FromContext(e.Request.Context())
	if in == nil {
		panic(vm.NewTypeError("for internal use"))
	}
	arg := call.Argument(0)
	if in.Job != nil {
		arg = vm.ToValue(in.Job)
	}

	result, err := interruptible(e.Request.Context(), vm, func() (goja.Value, error) { return handler(goja.Undefined(), arg) })
	if err != nil {
		var thrown *goja.Exception
		if errors.As(err, &thrown) {
			panic(thrown.Value()) // PocketBase turns it into an error response
		}
		panic(vm.NewGoError(err))
	}
	if in.Job == nil {
		return result
	}
	if err := e.JSON(http.StatusOK, map[string]any{"result": result.Export()}); err != nil {
		panic(vm.NewGoError(err))
	}
	return goja.Undefined()
}

func interruptible(ctx context.Context, vm *goja.Runtime, f func() (goja.Value, error)) (goja.Value, error) {
	var mu sync.Mutex
	finished := false
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if !finished {
			vm.Interrupt(fmt.Sprintf("stopped: %v", ctx.Err()))
		}
	})
	defer func() {
		stop()
		mu.Lock()
		defer mu.Unlock()
		finished = true
		// The runtime goes back to a pool, where the next handler would stop.
		vm.ClearInterrupt()
	}()
	return f()
}
