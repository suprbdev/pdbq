package exec

import (
	"context"
	"reflect"
	"testing"
)

type settingsHook struct{ key, value string }

func (h settingsHook) BeforeOperation(ctx context.Context, op *Operation) (context.Context, error) {
	op.Settings[h.key] = h.value
	return ctx, nil
}

func (settingsHook) AfterOperation(context.Context, *Operation, *Result) {}

func TestOperationSettings(t *testing.T) {
	static := map[string]string{"app.media_url": "m", "app.locale": "en"}
	for _, tc := range []struct {
		name    string
		static  map[string]string
		request map[string]string
		hooks   []RequestHook
		want    map[string]string
	}{
		{name: "none"},
		{name: "static", static: static, want: static},
		{name: "request over static", static: static, request: map[string]string{"app.locale": "fr"},
			want: map[string]string{"app.media_url": "m", "app.locale": "fr"}},
		{name: "hook alone", hooks: []RequestHook{settingsHook{"app.tenant", "7"}},
			want: map[string]string{"app.tenant": "7"}},
		{name: "hook over static", static: static, hooks: []RequestHook{settingsHook{"app.locale", "de"}},
			want: map[string]string{"app.media_url": "m", "app.locale": "de"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeBatch{attempts: []attempt{{stmts: map[string]outcome{"a": {raw: `1`}}}}}
			e := newBatchExecutor(t, Options{Settings: tc.static}, f)
			e.Hooks = tc.hooks
			query := `{ a: userById(id: 1) { id } }`
			if tc.want == nil {
				query = `{ __typename }`
			}
			res := e.Execute(context.Background(), Request{Query: query, Settings: tc.request})
			if tc.want == nil {
				if len(f.calls) != 0 {
					t.Fatalf("a transaction without settings: %+v", f.calls)
				}
				return
			}
			if got, want := resultJSON(t, res), `{"data":{"a":1}}`; got != want {
				t.Fatalf("response = %s, want %s", got, want)
			}
			if len(f.calls) != 1 || !f.calls[0].opts.RLS || !reflect.DeepEqual(f.calls[0].id.Settings, tc.want) {
				t.Fatalf("calls = %+v, want one with settings %v", f.calls, tc.want)
			}
		})
	}
	if !reflect.DeepEqual(static, map[string]string{"app.media_url": "m", "app.locale": "en"}) {
		t.Fatalf("a request changed the configured settings: %v", static)
	}
}
