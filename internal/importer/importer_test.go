package importer_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/importer"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
)

// parseSinglePlan is a test helper asserting that res.YAML parses back cleanly
// as a single Lemmings plan matching res.StepCount.
func parseSinglePlan(t *testing.T, res *importer.Result, maxSteps int) *plan.Plan {
	t.Helper()
	if maxSteps <= 0 {
		maxSteps = importer.DefaultMaxSteps
	}
	plans, err := plan.ParsePlanYAML(strings.NewReader(res.YAML), "test-plan", res.BaseURL, maxSteps)
	if err != nil {
		t.Fatalf("ParsePlanYAML failed on imported YAML: %v\nYAML:\n%s", err, res.YAML)
	}
	if len(plans) != 1 {
		t.Fatalf("ParsePlanYAML returned %d plans, want 1", len(plans))
	}
	if len(plans[0].Items) != res.StepCount {
		t.Fatalf("parsed step count = %d, want Result.StepCount = %d", len(plans[0].Items), res.StepCount)
	}
	if plans[0].Loop {
		t.Errorf("imported plan Loop = true, want false")
	}
	return plans[0]
}

func TestImport_DispatchAndValidationErrors(t *testing.T) {
	t.Parallel()

	t.Run("dispatches curl format case-insensitively", func(t *testing.T) {
		res, err := importer.Import("  CURL ", strings.NewReader("curl https://api.example.test/health"), importer.Options{Name: "health"})
		if err != nil {
			t.Fatalf("Import(CURL) unexpected error: %v", err)
		}
		if res.BaseURL != "https://api.example.test" || res.StepCount != 1 {
			t.Fatalf("Import(CURL) = {BaseURL:%q, StepCount:%d}, want {https://api.example.test, 1}", res.BaseURL, res.StepCount)
		}
		p := parseSinglePlan(t, res, 0)
		if p.Name != "health" {
			t.Errorf("plan name = %q, want %q", p.Name, "health")
		}
	})

	t.Run("rejects unknown format", func(t *testing.T) {
		if _, err := importer.Import("postman", strings.NewReader("{}"), importer.Options{}); err == nil {
			t.Fatal("Import(postman) = nil error, want error")
		}
	})

	t.Run("rejects nil reader", func(t *testing.T) {
		if _, err := importer.Import(importer.FormatCurl, nil, importer.Options{}); err == nil {
			t.Fatal("Import(curl, nil) = nil error, want error")
		}
	})

	t.Run("rejects base URL containing userinfo", func(t *testing.T) {
		syntheticCred := "synthetic-unit-val"
		badBase := "https://" + "demo" + ":" + syntheticCred + "@api.example.test"
		_, err := importer.ImportCurl(
			strings.NewReader("curl https://api.example.test/health"),
			importer.Options{BaseURL: badBase},
		)
		if err == nil {
			t.Fatal("ImportCurl with userinfo in BaseURL = nil error, want error")
		}
		if strings.Contains(err.Error(), syntheticCred) {
			t.Errorf("error leaked credential from BaseURL: %v", err)
		}
	})

	t.Run("enforces MaxInputBytes bound", func(t *testing.T) {
		oversized := bytes.NewReader(bytes.Repeat([]byte("a"), importer.MaxInputBytes+1))
		if _, err := importer.ImportCurl(oversized, importer.Options{}); err == nil {
			t.Fatal("ImportCurl on oversized input = nil error, want error")
		}
	})
}

func TestImportCurl_RequestsFlagsAndQuoting(t *testing.T) {
	t.Parallel()

	input := `
# Multi-command cURL script with continuations, flags, and quoting styles
curl -sSL -k --compressed \
  -H "Accept: application/json" \
  https://shop.example.test/v1/catalog?category=books | jq .

curl -X POST https://shop.example.test/v1/orders \
  -H 'Content-Type: application/json' \
  -H "X-Trace-Source: smoke" \
  --data-raw '{"sku":"book-42","qty":2,"note":"price $5 ${KEEP_LITERAL} {{keep}}"}'

curl --json '{"email":"buyer@example.test","confirm":true}' https://shop.example.test/v1/checkout

curl -G --data-urlencode "q=go concurrency" -d "page=2" https://shop.example.test/v1/search

curl -I https://shop.example.test/v1/health

curl -X POST https://shop.example.test/v1/feedback \
  -d "rating=5" \
  -d "comment=great"

curl -X POST https://shop.example.test/v1/ansi \
  -H "Content-Type: text/plain" \
  --data-raw $'line1\nline2\t\'quoted\''

# Off-origin command must be skipped with a warning
curl https://other.example.test/ignored
`

	res, err := importer.ImportCurl(strings.NewReader(input), importer.Options{Name: "shop-smoke"})
	if err != nil {
		t.Fatalf("ImportCurl failed: %v", err)
	}

	if res.BaseURL != "https://shop.example.test" {
		t.Errorf("BaseURL = %q, want %q", res.BaseURL, "https://shop.example.test")
	}
	if res.StepCount != 7 {
		t.Fatalf("StepCount = %d, want 7 (warnings=%v)", res.StepCount, res.Warnings)
	}

	// Verify TLS -k warning and off-origin warning were recorded.
	hasTLSWarn := false
	hasOffOriginWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "strict TLS 1.2+") {
			hasTLSWarn = true
		}
		if strings.Contains(w, "off-origin") {
			hasOffOriginWarn = true
		}
	}
	if !hasTLSWarn {
		t.Errorf("expected strict TLS 1.2+ warning for -k, got warnings: %v", res.Warnings)
	}
	if !hasOffOriginWarn {
		t.Errorf("expected off-origin warning, got warnings: %v", res.Warnings)
	}

	p := parseSinglePlan(t, res, 0)

	// Step 0: GET /v1/catalog?category=books
	if p.Items[0].Method != http.MethodGet || p.Items[0].Path != "/v1/catalog?category=books" {
		t.Errorf("step 0 = %s %s, want GET /v1/catalog?category=books", p.Items[0].Method, p.Items[0].Path)
	}

	// Step 1: POST JSON with escaped ${...} and {{...}} round-tripping cleanly.
	if p.Items[1].Method != http.MethodPost || p.Items[1].Path != "/v1/orders" {
		t.Errorf("step 1 = %s %s, want POST /v1/orders", p.Items[1].Method, p.Items[1].Path)
	}
	vs := plan.NewVarStore()
	renderedBody, err := vs.Render(p.Items[1].Body, nil)
	if err != nil {
		t.Fatalf("VarStore.Render(step 1 body) failed: %v", err)
	}
	wantBody := `{"sku":"book-42","qty":2,"note":"price $5 ${KEEP_LITERAL} {{keep}}"}`
	if renderedBody != wantBody {
		t.Errorf("step 1 rendered body = %q, want %q", renderedBody, wantBody)
	}

	// Step 2: --json implies POST + Content-Type + Accept JSON headers.
	if p.Items[2].Method != http.MethodPost || p.Items[2].Body != `{"email":"buyer@example.test","confirm":true}` {
		t.Errorf("step 2 = %s body=%q, want POST with JSON body", p.Items[2].Method, p.Items[2].Body)
	}
	gotCT, gotAccept := "", ""
	for _, h := range p.Items[2].WithHeaders {
		if h.Key == "Content-Type" {
			gotCT = h.Value
		}
		if h.Key == "Accept" {
			gotAccept = h.Value
		}
	}
	if gotCT != "application/json" || gotAccept != "application/json" {
		t.Errorf("step 2 headers Content-Type=%q Accept=%q, want application/json for both", gotCT, gotAccept)
	}

	// Step 3: -G appends --data-urlencode and -d to query string.
	if p.Items[3].Method != http.MethodGet || p.Items[3].Path != "/v1/search?q=go+concurrency&page=2" {
		t.Errorf("step 3 = %s %s, want GET /v1/search?q=go+concurrency&page=2", p.Items[3].Method, p.Items[3].Path)
	}

	// Step 4: -I -> HEAD
	if p.Items[4].Method != http.MethodHead || p.Items[4].Path != "/v1/health" {
		t.Errorf("step 4 = %s %s, want HEAD /v1/health", p.Items[4].Method, p.Items[4].Path)
	}

	// Step 5: -d k=v form pairs -> with-body
	if len(p.Items[5].WithBody) != 2 || p.Items[5].WithBody[0].Key != "rating" || p.Items[5].WithBody[1].Value != "great" {
		t.Errorf("step 5 with-body = %+v, want [{rating 5} {comment great}]", p.Items[5].WithBody)
	}

	// Step 6: ANSI-C $'...' decoded newlines, tabs, and single quotes.
	wantANSI := "line1\nline2\t'quoted'"
	if p.Items[6].Body != wantANSI {
		t.Errorf("step 6 body = %q, want %q", p.Items[6].Body, wantANSI)
	}
}

func TestImportCurl_MultipartForm(t *testing.T) {
	t.Parallel()

	input := `curl -X POST https://upload.example.test/v1/files \
  -F "title=quarterly report" \
  -F "empty=" \
  -F "doc=@reports/q4.pdf;filename=summary.pdf;type=application/pdf" \
  -F "escape=@../../unsafe/photo.png"`

	res, err := importer.ImportCurl(strings.NewReader(input), importer.Options{})
	if err != nil {
		t.Fatalf("ImportCurl multipart failed: %v", err)
	}
	p := parseSinglePlan(t, res, 0)
	if len(p.Items) != 1 || len(p.Items[0].Multipart) != 4 {
		t.Fatalf("got %d multipart fields, want 4", len(p.Items[0].Multipart))
	}

	mp := p.Items[0].Multipart
	if mp[0].Name != "title" || mp[0].Value != "quarterly report" || mp[0].File != "" {
		t.Errorf("mp[0] = %+v, want text field title", mp[0])
	}
	if mp[1].Name != "empty" || mp[1].Value != "" || mp[1].File != "" {
		t.Errorf("mp[1] = %+v, want empty text field", mp[1])
	}
	if mp[2].Name != "doc" || mp[2].File != "reports/q4.pdf" || mp[2].Filename != "summary.pdf" || mp[2].ContentType != "application/pdf" {
		t.Errorf("mp[2] = %+v, want file reports/q4.pdf with filename/content-type", mp[2])
	}
	// Unsafe relative traversal path must be sanitized to basename so ParsePlanYAML succeeds.
	if mp[3].Name != "escape" || mp[3].File != "photo.png" {
		t.Errorf("mp[3] = %+v, want normalized file photo.png", mp[3])
	}
}

func TestImportCurl_CredentialRedaction(t *testing.T) {
	t.Parallel()

	// Use obviously synthetic test values that cannot resemble real provider tokens (S1).
	fakeVals := []string{
		"fake-bearer-001",
		"fake-proxy-002",
		"fake-cookie-003",
		"fake-setcookie-004",
		"fake-xapikey-005",
		"fake-apikey-006",
		"fake-authtok-007",
		"fake-acctok-008",
		"fake-seckey-009",
		"fake-sesstok-010",
		"fakeuser:fakepass-011",
		"fake-cookieflag-012",
		"fake-querytok-013",
		"fakeurluser:fakeurlpass-014",
	}

	input := fmt.Sprintf(`curl https://%s@secure.example.test/v1/account?page=1\&api_key=%s \
  -H "Authorization: Bearer %s" \
  -H "Proxy-Authorization: Basic %s" \
  -H "Cookie: sid=%s" \
  -H "Set-Cookie: sid=%s" \
  -H "X-Api-Key: %s" \
  -H "Api-Key: %s" \
  -H "X-Auth-Token: %s" \
  -H "X-Access-Token: %s" \
  -H "X-Secret-Key: %s" \
  -H "X-Session-Token: %s" \
  -H "X-Safe-Header: keep-me" \
  -u "%s" \
  -b "session=%s"`,
		fakeVals[13], fakeVals[12],
		fakeVals[0], fakeVals[1], fakeVals[2], fakeVals[3],
		fakeVals[4], fakeVals[5], fakeVals[6], fakeVals[7],
		fakeVals[8], fakeVals[9], fakeVals[10], fakeVals[11],
	)

	res, err := importer.ImportCurl(strings.NewReader(input), importer.Options{})
	if err != nil {
		t.Fatalf("ImportCurl failed: %v", err)
	}

	for _, secret := range fakeVals {
		if strings.Contains(res.YAML, secret) {
			t.Errorf("generated YAML leaked credential %q", secret)
		}
		for _, w := range res.Warnings {
			if strings.Contains(w, secret) {
				t.Errorf("warning leaked credential %q: %q", secret, w)
			}
		}
	}

	if !strings.Contains(res.YAML, "-auth-bearer-file") || !strings.Contains(res.YAML, "-header-file") || !strings.Contains(res.YAML, "chmod 600") {
		t.Errorf("expected credential guidance comment in YAML banner:\n%s", res.YAML)
	}

	wantRedacted := []string{
		"Api-Key",
		"Authorization",
		"Cookie",
		"Proxy-Authorization",
		"Set-Cookie",
		"X-Access-Token",
		"X-Api-Key",
		"X-Auth-Token",
		"X-Secret-Key",
		"X-Session-Token",
	}
	for _, want := range wantRedacted {
		if !slices.Contains(res.RedactedHeaders, want) {
			t.Errorf("RedactedHeaders = %v, missing %q", res.RedactedHeaders, want)
		}
	}

	p := parseSinglePlan(t, res, 0)
	if p.Items[0].Path != "/v1/account?page=1" {
		t.Errorf("step path = %q, want %q (api_key scrubbed)", p.Items[0].Path, "/v1/account?page=1")
	}
	if len(p.Items[0].WithHeaders) != 1 || p.Items[0].WithHeaders[0].Key != "X-Safe-Header" {
		t.Errorf("step headers = %+v, want only X-Safe-Header", p.Items[0].WithHeaders)
	}
}

func TestImportHAR_AssetFilteringOriginAndRedaction(t *testing.T) {
	t.Parallel()

	// Assemble synthetic query URL at runtime so no secret-shaped URL appears as a literal (S1, S4).
	harItemsURL := fmt.Sprintf("https://app.example.test/api/items?page=2&%s=%s&%s=%s",
		"token", "fake-har-qtok-1", "secret", "fake-har-qsec-2")
	harJSON := fmt.Sprintf(`{
  "log": {
    "version": "1.2",
    "entries": [
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/static/app.css",
          "headers": []
        },
        "response": { "status": 200, "content": { "mimeType": "text/css" } }
      },
      {
        "request": {
          "method": "GET",
          "url": %q,
          "headers": [
            { "name": ":authority", "value": "app.example.test" },
            { "name": "Host", "value": "app.example.test" },
            { "name": "Content-Length", "value": "0" },
            { "name": "Accept-Encoding", "value": "gzip, br" },
            { "name": "Connection", "value": "keep-alive" },
            { "name": "User-Agent", "value": "Browser/1.0" },
            { "name": "Referer", "value": "https://app.example.test/" },
            { "name": "Origin", "value": "https://app.example.test" },
            { "name": "Sec-Fetch-Mode", "value": "cors" },
            { "name": "Authorization", "value": "Bearer fake-har-bearer-3" },
            { "name": "Cookie", "value": "sid=fake-har-cookie-4" },
            { "name": "X-Api-Key", "value": "fake-har-apikey-5" },
            { "name": "Accept", "value": "application/json" },
            { "name": "X-Correlation-Id", "value": "corr-99" }
          ],
          "cookies": [
            { "name": "sid", "value": "fake-har-cookie-4" }
          ]
        },
        "response": { "status": 200, "content": { "mimeType": "application/json" } }
      },
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/dynamic/avatar",
          "headers": []
        },
        "response": { "status": 200, "content": { "mimeType": "image/webp" } }
      },
      {
        "request": {
          "method": "GET",
          "url": "https://analytics.external.test/pixel",
          "headers": []
        },
        "response": { "status": 204, "content": { "mimeType": "application/json" } }
      },
      {
        "request": {
          "method": "POST",
          "url": "https://app.example.test/api/orders",
          "headers": [
            { "name": "Content-Type", "value": "application/json" }
          ],
          "postData": {
            "mimeType": "application/json",
            "text": "{\"item\":\"widget\",\"qty\":3}"
          }
        },
        "response": { "status": 201, "content": { "mimeType": "application/json" } }
      },
      {
        "request": {
          "method": "POST",
          "url": "https://app.example.test/api/search",
          "headers": [],
          "postData": {
            "mimeType": "application/x-www-form-urlencoded",
            "params": [
              { "name": "q", "value": "lemmings" },
              { "name": "limit", "value": "25" }
            ]
          }
        },
        "response": { "status": 500, "content": { "mimeType": "application/json" } }
      }
    ]
  }
}`, harItemsURL)

	res, err := importer.ImportHAR(strings.NewReader(harJSON), importer.Options{})
	if err != nil {
		t.Fatalf("ImportHAR failed: %v", err)
	}

	if res.BaseURL != "https://app.example.test" {
		t.Errorf("BaseURL = %q, want %q", res.BaseURL, "https://app.example.test")
	}
	if res.StepCount != 3 {
		t.Fatalf("StepCount = %d, want 3 (warnings=%v)", res.StepCount, res.Warnings)
	}

	for _, secret := range []string{"fake-har-qtok-1", "fake-har-qsec-2", "fake-har-bearer-3", "fake-har-cookie-4", "fake-har-apikey-5"} {
		if strings.Contains(res.YAML, secret) {
			t.Errorf("HAR YAML leaked secret %q", secret)
		}
	}
	for _, wantHdr := range []string{"Authorization", "Cookie", "X-Api-Key"} {
		if !slices.Contains(res.RedactedHeaders, wantHdr) {
			t.Errorf("RedactedHeaders = %v, missing %q", res.RedactedHeaders, wantHdr)
		}
	}

	p := parseSinglePlan(t, res, 0)

	// Step 0: GET /api/items?page=2 with only safe headers.
	if p.Items[0].Path != "/api/items?page=2" {
		t.Errorf("step 0 path = %q, want %q", p.Items[0].Path, "/api/items?page=2")
	}
	if len(p.Items[0].WithHeaders) != 2 {
		t.Errorf("step 0 headers = %+v, want [Accept, X-Correlation-Id]", p.Items[0].WithHeaders)
	}
	if p.Items[0].WantStatus.String() != "200" {
		t.Errorf("step 0 want-status = %q, want 200", p.Items[0].WantStatus.String())
	}

	// Step 1: POST JSON with recorded 201 status.
	if p.Items[1].Body != `{"item":"widget","qty":3}` || p.Items[1].WantStatus.String() != "201" {
		t.Errorf("step 1 = body=%q status=%q, want JSON body and 201", p.Items[1].Body, p.Items[1].WantStatus.String())
	}

	// Step 2: POST form params with 500 response -> want-status omitted (defaults to 2xx).
	if len(p.Items[2].WithBody) != 2 || !p.Items[2].WantStatus.IsEmpty() {
		t.Errorf("step 2 = with-body=%+v want-status=%v, want 2 form params and empty want-status", p.Items[2].WithBody, p.Items[2].WantStatus)
	}

	// Re-run with IncludeAssets: true -> includes app.css and dynamic/avatar (5 steps total).
	resAssets, err := importer.ImportHAR(strings.NewReader(harJSON), importer.Options{IncludeAssets: true})
	if err != nil {
		t.Fatalf("ImportHAR(IncludeAssets: true) failed: %v", err)
	}
	if resAssets.StepCount != 5 {
		t.Errorf("IncludeAssets StepCount = %d, want 5", resAssets.StepCount)
	}
	parseSinglePlan(t, resAssets, 0)
}

func TestImportOpenAPI_30YAML_ReadOnlyVsMutationsAndRenderValidJSON(t *testing.T) {
	t.Parallel()

	specYAML := `
openapi: "3.0.3"
info:
  title: Orders API
  version: "1.0"
servers:
  - url: https://{env}.orders.example.test/{ver}
    variables:
      env:
        default: staging
      ver:
        default: v2
security:
  - bearerAuth: []
components:
  securitySchemes:
    bearerAuth:
      type: http
      scheme: bearer
  parameters:
    TraceHeader:
      name: X-Trace-Kind
      in: header
      required: true
      schema:
        type: string
        enum: [load, canary]
  schemas:
    OrderCreate:
      type: object
      properties:
        id:
          type: string
          format: uuid
        email:
          type: string
          format: email
        created_at:
          type: string
          format: date-time
        ship_date:
          type: string
          format: date
        client_ip:
          type: string
          format: ipv4
        client_ip6:
          type: string
          format: ipv6
        callback:
          type: string
          format: uri
        status:
          type: string
          enum: ["pending", "confirmed", "quote\"val"]
        priority:
          type: integer
          enum: [1, 2, 3]
        quantity:
          type: integer
          minimum: 1
          maximum: 50
        price:
          type: number
          minimum: 5
          maximum: 250
        express:
          type: boolean
        note:
          type: string
        tags:
          type: array
          items:
            type: string
paths:
  /orders/{orderId}:
    parameters:
      - name: orderId
        in: path
        required: true
        schema:
          type: string
          format: uuid
    get:
      operationId: getOrder
      parameters:
        - $ref: "#/components/parameters/TraceHeader"
        - name: expand
          in: query
          required: true
          schema:
            type: boolean
      responses:
        "200":
          description: ok
    delete:
      operationId: deleteOrder
      responses:
        "204":
          description: deleted
  /orders:
    post:
      operationId: createOrder
      requestBody:
        required: true
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/OrderCreate"
      responses:
        "201":
          description: created
    get:
      operationId: listOrders
      responses:
        "200":
          description: ok
`

	// Default (!IncludeMutations): only safe GET/HEAD operations in deterministic path/method order.
	resRO, err := importer.ImportOpenAPI(strings.NewReader(specYAML), importer.Options{})
	if err != nil {
		t.Fatalf("ImportOpenAPI (read-only) failed: %v", err)
	}
	if resRO.BaseURL != "https://staging.orders.example.test" {
		t.Errorf("BaseURL = %q, want %q", resRO.BaseURL, "https://staging.orders.example.test")
	}
	if resRO.StepCount != 2 {
		t.Fatalf("read-only StepCount = %d, want 2 (warnings=%v)", resRO.StepCount, resRO.Warnings)
	}
	if !strings.Contains(resRO.YAML, "-auth-bearer-file") || !strings.Contains(resRO.YAML, "-header-file") {
		t.Errorf("expected auth notice comment in OpenAPI YAML:\n%s", resRO.YAML)
	}
	pRO := parseSinglePlan(t, resRO, 0)
	if pRO.Items[0].Name != "listOrders" || pRO.Items[1].Name != "getOrder" {
		t.Errorf("read-only order = [%s, %s], want [listOrders, getOrder]", pRO.Items[0].Name, pRO.Items[1].Name)
	}
	if pRO.Items[1].Path != "/v2/orders/{{uuid}}?expand={{rand_bool}}" {
		t.Errorf("getOrder path = %q, want /v2/orders/{{uuid}}?expand={{rand_bool}}", pRO.Items[1].Path)
	}

	// With IncludeMutations: true -> GET /orders, POST /orders, GET /orders/{id}, DELETE /orders/{id}.
	resAll, err := importer.ImportOpenAPI(strings.NewReader(specYAML), importer.Options{IncludeMutations: true})
	if err != nil {
		t.Fatalf("ImportOpenAPI (mutations) failed: %v", err)
	}
	if resAll.StepCount != 4 {
		t.Fatalf("mutations StepCount = %d, want 4", resAll.StepCount)
	}
	pAll := parseSinglePlan(t, resAll, 0)

	gotNames := []string{pAll.Items[0].Name, pAll.Items[1].Name, pAll.Items[2].Name, pAll.Items[3].Name}
	wantNames := []string{"listOrders", "createOrder", "getOrder", "deleteOrder"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("operation order = %v, want %v", gotNames, wantNames)
	}

	// Verify EVERY generated template expression renders via VarStore.Render to valid JSON!
	vs := plan.NewVarStore()
	evalCtx := &plan.EvalContext{
		RNG: rand.New(rand.NewSource(42)),
		Now: func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) },
	}

	for _, item := range pAll.Items {
		if _, err := vs.Render(item.Path, evalCtx); err != nil {
			t.Errorf("Render path %q failed: %v", item.Path, err)
		}
		for _, h := range item.WithHeaders {
			if _, err := vs.Render(h.Value, evalCtx); err != nil {
				t.Errorf("Render header %q=%q failed: %v", h.Key, h.Value, err)
			}
		}
	}

	createStep := pAll.Items[1]
	if createStep.WantStatus.String() != "201" {
		t.Errorf("createOrder want-status = %q, want 201", createStep.WantStatus.String())
	}

	// Render multiple times across different RNG draws to verify every enum choice
	// (including embedded quotes) produces valid JSON with proper scalar types.
	for iter := range 20 {
		rendered, err := vs.Render(createStep.Body, evalCtx)
		if err != nil {
			t.Fatalf("iter %d: Render(createOrder body) failed: %v\ntemplate:\n%s", iter, err, createStep.Body)
		}
		if !json.Valid([]byte(rendered)) {
			t.Fatalf("iter %d: rendered body is not valid JSON:\n%s", iter, rendered)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(rendered), &obj); err != nil {
			t.Fatalf("iter %d: json.Unmarshal failed: %v\nbody:\n%s", iter, err, rendered)
		}
		if _, ok := obj["quantity"].(float64); !ok {
			t.Errorf("quantity decoded as %T, want JSON number", obj["quantity"])
		}
		if _, ok := obj["price"].(float64); !ok {
			t.Errorf("price decoded as %T, want JSON number", obj["price"])
		}
		if _, ok := obj["express"].(bool); !ok {
			t.Errorf("express decoded as %T, want JSON bool", obj["express"])
		}
		if _, ok := obj["priority"].(float64); !ok {
			t.Errorf("priority enum decoded as %T, want JSON number", obj["priority"])
		}
		if emailStr, ok := obj["email"].(string); !ok || !strings.Contains(emailStr, "@") {
			t.Errorf("email = %v, want email string", obj["email"])
		}
		if cbStr, ok := obj["callback"].(string); !ok || !strings.HasPrefix(cbStr, "https://example.test/") {
			t.Errorf("callback = %v, want https://example.test/... URI", obj["callback"])
		}
	}
}

func TestImportOpenAPI_31JSON_CyclicRefsAndFallbackBaseURL(t *testing.T) {
	t.Parallel()

	specJSON := `{
  "openapi": "3.1.0",
  "info": { "title": "Graph API", "version": "1.0.0" },
  "components": {
    "schemas": {
      "Node": {
        "type": "object",
        "properties": {
          "id": { "type": ["string", "null"], "format": "uuid" },
          "parent": { "$ref": "#/components/schemas/Node" },
          "children": {
            "type": "array",
            "items": { "$ref": "#/components/schemas/Node" }
          },
          "peer": { "$ref": "#/components/schemas/Peer" }
        }
      },
      "Peer": {
        "type": "object",
        "properties": {
          "back": { "$ref": "#/components/schemas/Node" },
          "weight": { "type": ["number", "null"] }
        }
      }
    }
  },
  "paths": {
    "/nodes": {
      "post": {
        "operationId": "createNode",
        "requestBody": {
          "content": {
            "application/json": {
              "schema": { "$ref": "#/components/schemas/Node" }
            }
          }
        },
        "responses": { "200": { "description": "ok" } }
      }
    }
  }
}`

	res, err := importer.ImportOpenAPI(strings.NewReader(specJSON), importer.Options{IncludeMutations: true})
	if err != nil {
		t.Fatalf("ImportOpenAPI 3.1 cyclic spec failed: %v", err)
	}
	if res.BaseURL != "https://api.example.test" {
		t.Errorf("BaseURL = %q, want fallback https://api.example.test", res.BaseURL)
	}
	if len(res.Warnings) == 0 {
		t.Errorf("expected warning for missing OpenAPI servers")
	}

	p := parseSinglePlan(t, res, 0)
	vs := plan.NewVarStore()
	evalCtx := &plan.EvalContext{RNG: rand.New(rand.NewSource(7))}
	rendered, err := vs.Render(p.Items[0].Body, evalCtx)
	if err != nil {
		t.Fatalf("Render cyclic JSON body failed: %v\ntemplate:\n%s", err, p.Items[0].Body)
	}
	if !json.Valid([]byte(rendered)) {
		t.Fatalf("rendered cyclic JSON body is invalid:\n%s", rendered)
	}

	// Also verify Swagger 2.0 is rejected cleanly.
	if _, err := importer.ImportOpenAPI(strings.NewReader(`{"swagger":"2.0","paths":{}}`), importer.Options{}); err == nil {
		t.Error("ImportOpenAPI(swagger 2.0) = nil error, want error")
	}
}

func TestImport_MaxStepsTruncation(t *testing.T) {
	t.Parallel()

	var sb strings.Builder
	for i := range 5 {
		fmt.Fprintf(&sb, "curl https://cap.example.test/step/%d\n", i+1)
	}
	res, err := importer.ImportCurl(strings.NewReader(sb.String()), importer.Options{MaxSteps: 2})
	if err != nil {
		t.Fatalf("ImportCurl(MaxSteps=2) failed: %v", err)
	}
	if res.StepCount != 2 {
		t.Fatalf("StepCount = %d, want 2", res.StepCount)
	}
	hasTruncWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "truncated") {
			hasTruncWarn = true
		}
	}
	if !hasTruncWarn {
		t.Errorf("expected truncation warning, got %v", res.Warnings)
	}
	parseSinglePlan(t, res, 2)
}

func TestImportOpenAPI_CombinatorsAndFormBodies(t *testing.T) {
	t.Parallel()

	spec := `
openapi: "3.0.3"
servers:
  - url: https://combo.example.test
components:
  requestBodies:
    UpdateWidget:
      content:
        application/json:
          schema:
            allOf:
              - $ref: "#/components/schemas/BaseEntity"
              - type: object
                properties:
                  choice:
                    oneOf:
                      - type: "null"
                      - type: string
                        format: email
  schemas:
    BaseEntity:
      type: object
      properties:
        id:
          type: string
          format: uuid
paths:
  /widgets/{id}:
    put:
      operationId: updateWidget
      requestBody:
        $ref: "#/components/requestBodies/UpdateWidget"
      responses:
        "200":
          description: updated
    patch:
      operationId: patchWidgetForm
      requestBody:
        content:
          application/x-www-form-urlencoded:
            schema:
              type: object
              properties:
                label:
                  type: string
      responses:
        "200":
          description: patched
    options:
      operationId: optionsWidget
      responses:
        "204":
          description: ok
`

	res, err := importer.ImportOpenAPI(strings.NewReader(spec), importer.Options{IncludeMutations: true})
	if err != nil {
		t.Fatalf("ImportOpenAPI combinators failed: %v", err)
	}
	p := parseSinglePlan(t, res, 0)
	if len(p.Items) != 3 {
		t.Fatalf("got %d steps, want 3 (OPTIONS, PUT, PATCH)", len(p.Items))
	}
	// Deterministic method order: OPTIONS before PUT before PATCH.
	if p.Items[0].Method != http.MethodOptions || p.Items[1].Method != http.MethodPut || p.Items[2].Method != http.MethodPatch {
		t.Errorf("methods = [%s %s %s], want [OPTIONS PUT PATCH]", p.Items[0].Method, p.Items[1].Method, p.Items[2].Method)
	}
	vs := plan.NewVarStore()
	evalCtx := &plan.EvalContext{RNG: rand.New(rand.NewSource(99))}
	rendered, err := vs.Render(p.Items[1].Body, evalCtx)
	if err != nil || !json.Valid([]byte(rendered)) {
		t.Fatalf("PUT body failed to render valid JSON: err=%v body=%s", err, rendered)
	}
	if !strings.Contains(rendered, "@example.test") {
		t.Errorf("expected oneOf email branch in rendered PUT body: %s", rendered)
	}
	if len(p.Items[2].WithBody) != 1 || p.Items[2].WithBody[0].Key != "label" {
		t.Errorf("PATCH with-body = %+v, want [{label {{word}}}]", p.Items[2].WithBody)
	}
}

func TestImportOpenAPI_DAGAndYAMLAliasBudgetBounds(t *testing.T) {
	t.Parallel()

	const maxBodyBytes = 64 << 10

	assertBoundedValidJSON := func(t *testing.T, label, spec string) {
		t.Helper()
		start := time.Now()
		res, err := importer.ImportOpenAPI(strings.NewReader(spec), importer.Options{IncludeMutations: true})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("%s: ImportOpenAPI failed: %v", label, err)
		}
		if elapsed > 2*time.Second {
			t.Errorf("%s: ImportOpenAPI took %v, expected O(1)-bounded fast completion (<2s)", label, elapsed)
		}
		if res.StepCount != 1 {
			t.Fatalf("%s: StepCount = %d, want 1", label, res.StepCount)
		}
		p := parseSinglePlan(t, res, 0)
		body := p.Items[0].Body
		if body == "" {
			t.Fatalf("%s: generated JSON body is empty", label)
		}
		if len(body) > maxBodyBytes {
			t.Errorf("%s: generated body length = %d bytes, want <= %d", label, len(body), maxBodyBytes)
		}
		vs := plan.NewVarStore()
		evalCtx := &plan.EvalContext{
			RNG: rand.New(rand.NewSource(17)),
			Now: func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) },
		}
		rendered, err := vs.Render(body, evalCtx)
		if err != nil {
			t.Fatalf("%s: VarStore.Render failed: %v\ntemplate:\n%s", label, err, body)
		}
		if !json.Valid([]byte(rendered)) {
			t.Fatalf("%s: rendered body is not valid JSON:\n%s", label, rendered)
		}
	}

	t.Run("depth-14 branching $ref DAG stays bounded and valid JSON", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("{\"openapi\":\"3.0.3\",\"servers\":[{\"url\":\"https://dag.example.test\"}],\"components\":{\"schemas\":{")
		sb.WriteString("\"L0\":{\"type\":\"object\",\"properties\":{\"leaf\":{\"type\":\"string\"},\"tags\":{\"type\":\"array\",\"items\":{\"type\":\"string\"}}}}")
		for level := 1; level <= 14; level++ {
			prev := fmt.Sprintf("#/components/schemas/L%d", level-1)
			fmt.Fprintf(&sb, ",\"L%d\":{\"type\":\"object\",\"properties\":{\"a\":{\"$ref\":%q},\"b\":{\"$ref\":%q},\"c\":{\"$ref\":%q},\"d\":{\"$ref\":%q}}}",
				level, prev, prev, prev, prev)
		}
		sb.WriteString("}},\"paths\":{\"/boom\":{\"post\":{\"operationId\":\"postDag\",\"requestBody\":{\"content\":{\"application/json\":{\"schema\":{\"$ref\":\"#/components/schemas/L14\"}}}},\"responses\":{\"200\":{\"description\":\"ok\"}}}}}}")
		assertBoundedValidJSON(t, "$ref-dag-depth-14", sb.String())
	})

	t.Run("depth-14 branching YAML alias DAG stays bounded and valid JSON", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("openapi: \"3.0.3\"\n")
		sb.WriteString("servers:\n  - url: https://alias-dag.example.test\n")
		sb.WriteString("x-dag:\n")
		sb.WriteString("  l0: &l0\n")
		sb.WriteString("    type: object\n")
		sb.WriteString("    properties:\n")
		sb.WriteString("      leaf:\n        type: string\n")
		sb.WriteString("      arr:\n        type: array\n        items:\n          type: string\n")
		for level := 1; level <= 14; level++ {
			fmt.Fprintf(&sb, "  l%d: &l%d\n", level, level)
			sb.WriteString("    type: object\n")
			sb.WriteString("    properties:\n")
			for _, prop := range []string{"a", "b", "c", "d"} {
				fmt.Fprintf(&sb, "      %s: *l%d\n", prop, level-1)
			}
		}
		sb.WriteString("paths:\n  /alias-boom:\n    post:\n      operationId: postAliasDag\n")
		sb.WriteString("      requestBody:\n        content:\n          application/json:\n            schema: *l14\n")
		sb.WriteString("      responses:\n        '200':\n          description: ok\n")
		assertBoundedValidJSON(t, "yaml-alias-dag-depth-14", sb.String())
	})

	t.Run("allOf alias fan-out and oversized keys respect 64 KiB byte cap", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("openapi: \"3.0.3\"\n")
		sb.WriteString("servers:\n  - url: https://bytecap.example.test\n")
		sb.WriteString("x-big:\n")
		sb.WriteString("  chunk: &chunk\n")
		sb.WriteString("    type: object\n")
		sb.WriteString("    properties:\n")
		longKey := strings.Repeat("k", 512)
		for i := range 40 {
			fmt.Fprintf(&sb, "      %s_%02d:\n        type: string\n", longKey, i)
		}
		sb.WriteString("  outer: &outer\n")
		sb.WriteString("    type: object\n")
		sb.WriteString("    properties:\n")
		for i := range 8 {
			fmt.Fprintf(&sb, "      block_%d: *chunk\n", i)
		}
		sb.WriteString("paths:\n  /big:\n    post:\n      operationId: postBig\n")
		sb.WriteString("      requestBody:\n        content:\n          application/json:\n            schema:\n              allOf:\n")
		for range 10 {
			sb.WriteString("                - *outer\n")
		}
		sb.WriteString("      responses:\n        '200':\n          description: ok\n")
		assertBoundedValidJSON(t, "byte-cap-allof", sb.String())
	})
}

func ExampleImportCurl() {
	cmd := `curl -X POST https://api.example.test/v1/items -H "Content-Type: application/json" -d '{"name":"widget"}'`
	res, err := importer.ImportCurl(strings.NewReader(cmd), importer.Options{Name: "create-item"})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.BaseURL, res.StepCount)
	// Output:
	// https://api.example.test 1
}

func ExampleImportOpenAPI() {
	spec := `{"openapi":"3.0.3","servers":[{"url":"https://api.example.test"}],"paths":{"/health":{"get":{"operationId":"health","responses":{"200":{}}}}}}`
	res, err := importer.ImportOpenAPI(strings.NewReader(spec), importer.Options{Name: "api-smoke"})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.BaseURL, res.StepCount)
	// Output:
	// https://api.example.test 1
}

func FuzzImportCurl(f *testing.F) {
	seeds := []string{
		`curl https://api.example.test/health`,
		"curl -sSL -X POST https://api.example.test/v1/items \\\n  -H 'Authorization: Bearer fake-fuzz-tok' \\\n  --json '{\"a\":1}'",
		`curl -F "file=@../secret.txt;filename=a.txt;type=text/plain" -F "note=" https://api.example.test/upload`,
		`curl -G --data-urlencode "q=a b" -u "u:p" -b "c=1" https://api.example.test//double//slash?token=x`,
		`curl $'https://api.example.test/\x00test' -d '${UNSET_VAR}{{bad'`,
		`curl 'unterminated`,
		``,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64<<10 {
			return
		}
		res, err := importer.ImportCurl(strings.NewReader(input), importer.Options{MaxSteps: 20})
		if err != nil {
			return
		}
		if res == nil || res.StepCount <= 0 || res.BaseURL == "" {
			t.Fatalf("invalid non-error Result: %+v", res)
		}
		if _, err := plan.ParsePlanYAML(strings.NewReader(res.YAML), "fuzz", res.BaseURL, 20); err != nil {
			t.Fatalf("generated YAML failed ParsePlanYAML: %v\nYAML:\n%s", err, res.YAML)
		}
	})
}

func FuzzImportHAR(f *testing.F) {
	seeds := []string{
		`{"log":{"version":"1.2","entries":[{"request":{"method":"GET","url":"https://api.example.test/v1/users?token=fake&p=1","headers":[{"name":"Authorization","value":"Bearer fake"},{"name":"Accept","value":"application/json"}]},"response":{"status":200}}]}}`,
		`{"log":{"version":"1.2","entries":[{"request":{"method":"POST","url":"https://api.example.test/submit","postData":{"mimeType":"application/x-www-form-urlencoded","params":[{"name":"k","value":"${ENV}{{var}}"}]}},"response":{"status":201}}]}}`,
		`{"log":{"version":"1.2","entries":[{"request":{"method":"GET","url":"https://u:p@api.example.test//weird"},"response":{"status":302}}]}}`,
		`{"log":{"entries":[]}}`,
		`not-json`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64<<10 {
			return
		}
		res, err := importer.ImportHAR(strings.NewReader(input), importer.Options{MaxSteps: 20})
		if err != nil {
			return
		}
		if res == nil || res.StepCount <= 0 || res.BaseURL == "" {
			t.Fatalf("invalid non-error Result: %+v", res)
		}
		if _, err := plan.ParsePlanYAML(strings.NewReader(res.YAML), "fuzz", res.BaseURL, 20); err != nil {
			t.Fatalf("generated YAML failed ParsePlanYAML: %v\nYAML:\n%s", err, res.YAML)
		}
	})
}

func FuzzImportOpenAPI(f *testing.F) {
	seeds := []string{
		"openapi: 3.0.3\nservers:\n  - url: https://api.example.test\npaths:\n  /users/{id}:\n    get:\n      parameters:\n        - name: id\n          in: path\n          required: true\n          schema:\n            type: string\n            format: uuid\n      responses:\n        '200': {}\n",
		`{"openapi":"3.1.0","components":{"schemas":{"Loop":{"type":"object","properties":{"self":{"$ref":"#/components/schemas/Loop"},"n":{"type":["integer","null"]}}}}},"paths":{"/loop":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Loop"}}}},"responses":{"201":{}}}}}}`,
		`{"openapi":"3.0.0","paths":{"/x/{a}":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"string","enum":["a,b","c\"d"]}}}},"responses":{"200":{}}}}}}`,
		`{"swagger":"2.0"}`,
		``,
	}
	for _, s := range seeds {
		f.Add(s, false)
		f.Add(s, true)
	}

	f.Fuzz(func(t *testing.T, input string, includeMutations bool) {
		if len(input) > 64<<10 {
			return
		}
		res, err := importer.ImportOpenAPI(strings.NewReader(input), importer.Options{
			IncludeMutations: includeMutations,
			MaxSteps:         20,
		})
		if err != nil {
			return
		}
		if res == nil || res.StepCount <= 0 || res.BaseURL == "" {
			t.Fatalf("invalid non-error Result: %+v", res)
		}
		plans, err := plan.ParsePlanYAML(strings.NewReader(res.YAML), "fuzz", res.BaseURL, 20)
		if err != nil {
			t.Fatalf("generated YAML failed ParsePlanYAML: %v\nYAML:\n%s", err, res.YAML)
		}
		vs := plan.NewVarStore()
		ctx := &plan.EvalContext{RNG: rand.New(rand.NewSource(1))}
		for _, item := range plans[0].Items {
			if _, err := vs.Render(item.Path, ctx); err != nil {
				t.Fatalf("Render path %q failed: %v", item.Path, err)
			}
			if item.Body != "" {
				rendered, err := vs.Render(item.Body, ctx)
				if err != nil {
					t.Fatalf("Render body failed: %v\nbody:\n%s", err, item.Body)
				}
				if !json.Valid([]byte(rendered)) {
					t.Fatalf("OpenAPI rendered body is invalid JSON:\n%s\nfrom template:\n%s", rendered, item.Body)
				}
			}
		}
	})
}
