<p align="center">
  <img src="docs/assets/banner.svg" alt="RateGate — محدودکنندهٔ نرخ توزیع‌شده برای Go" width="820" />
</p>

<p align="center">
  <strong>محدودسازی نرخ؛ با رفتاری که در لحظه می‌بینید.</strong><br/>
  محدودکنندهٔ نرخ توزیع‌شده برای سرویس‌های Go — سطل توکن، پنجرهٔ لغزان و تطبیقی (AIMD) — روی gRPC و REST، در حافظه یا روی Redis و Redis Cluster.
</p>

<p align="center">
  <a href="https://github.com/Abolfazlrwm/rategate/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/Abolfazlrwm/rategate/ci.yml?branch=main&label=CI"></a>
  <a href="https://codecov.io/gh/Abolfazlrwm/rategate"><img alt="Coverage" src="https://codecov.io/gh/Abolfazlrwm/rategate/branch/main/graph/badge.svg"></a>
  <a href="https://github.com/Abolfazlrwm/rategate/releases"><img alt="Release" src="https://img.shields.io/github/v/release/Abolfazlrwm/rategate"></a>
  <a href="https://pkg.go.dev/github.com/Abolfazlrwm/rategate"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/Abolfazlrwm/rategate.svg"></a>
  <img alt="License" src="https://img.shields.io/github/license/Abolfazlrwm/rategate">
</p>

<p align="center">
  خواندن به: <a href="README.md">English</a> · <a href="README.fa.md">فارسی</a>
</p>

---

> ▶ **امتحانش کنید:** [پلی‌گراند مرورگری](https://abolfazlrwm.github.io/rategate/)
> (نسخهٔ آینه روی [Vercel](https://rategate-zeta.vercel.app/)) همان الگوریتم‌های
> سرور را داخل مرورگر اجرا می‌کند. یک سیاست تنظیم کنید، رگباری از درخواست
> بفرستید و ببینید کدام پذیرفته و کدام رد می‌شود؛ بدون بک‌اند و بدون ثبت‌نام.

<p align="center">
  <a href="https://abolfazlrwm.github.io/rategate/">
    <img src="docs/assets/screenshot.png" alt="پلی‌گراند RateGate" width="820" />
  </a>
</p>

**کدام عدد برای شما مهم است؟** [نتایج ثبت‌شده](benchmarks/latest.txt) زمان اجرای
الگوریتم‌ها در حافظه را نشان می‌دهد، نه سرعت پاسخ‌گویی HTTP. برای سنجش رفت‌وبرگشت
واقعی روی همان دستگاه، [آزمون HTTP محلی](docs/benchmarks.md#end-to-end-against-a-live-server)
را ببینید. سرعت هدف آزمون با تعداد پاسخ‌های موفق یکی نیست.

## چرا RateGate

بیشتر تیم‌ها با یک `INCR` و یک `EXPIRE` در Redis شروع می‌کنند. این روش تا
وقتی کار می‌کند که دو درخواست هم‌زمان نرسند، کلیدی بدون انقضا نماند و
سرویس به بیش از یک نمونه نرسد. RateGate سرویس کوچکی است که کنار API شما
اجرا می‌شود و همین بخش‌های به‌ظاهر ساده را درست انجام می‌دهد:

- **اتمیک.** هر بررسی یک بخش بحرانی واحد است: mutex خردشده در حافظه و یک
  `EVAL` لوآ در Redis یا Redis Cluster. در CI روی Redis واقعی آزموده می‌شود
  که از صدها درخواست هم‌زمان دقیقاً به اندازهٔ سقف پذیرفته شود.
- **سه الگوریتم.** سطل توکن، پنجرهٔ لغزان (سطل‌بندی‌شده یا تخمینی با
  حافظهٔ ثابت) و محدودکنندهٔ تطبیقی AIMD (فقط در ذخیره‌ساز حافظه).
- **بررسی وزن‌دار.** با فیلد `cost` یک درخواست می‌تواند N واحد مصرف کند؛
  مثلاً تعداد ردیف‌های یک درج دسته‌ای یا تعداد توکن‌های یک درخواست LLM.
- **دو پروتکل، یک رفتار.** gRPC و REST، SDK زبان Go برای هر دو، و
  میان‌افزار آماده برای Gin و `net/http`.
- **قابل بهره‌برداری.** سیاست‌ها بدون ری‌استارت عوض می‌شوند: یا از فایل
  پیکربندی (با SIGHUP یا پایش خودکار برای ConfigMap در کوبرنیتیز) یا از
  طریق API ادمین که با Redis بین همهٔ نمونه‌ها مشترک می‌شود،
  وضعیت یک کلید را می‌شود ریست کرد، و هنگام خاموش‌شدن ابتدا ترافیک تخلیه
  می‌شود. متریک Prometheus، قوانین هشدار، داشبورد Grafana و تریس
  OpenTelemetry آماده است.
- **پیش‌فرض‌های امن.** ورودی نامعتبر همیشه رد می‌شود و هیچ‌وقت به حالت
  fail-open نمی‌رود؛ کلیدهای API در زمان ثابت مقایسه می‌شوند؛ اندازهٔ کلید و
  بدنهٔ درخواست محدود است؛ و با `require_named_policies` می‌توانید جلوی
  تعیین سقف توسط خود کلاینت را بگیرید.

## شروع سریع

### Docker، ذخیره‌ساز حافظه

```bash
docker run --rm -p 8080:8080 -p 9090:9090 ghcr.io/abolfazlrwm/rategate:latest

curl -s -X POST localhost:8080/v1/check \
  -H 'content-type: application/json' \
  -d '{"key":"user:1","algorithm":"tokenbucket","limit":5,"refill_per_second":1}'
```

### Docker Compose با Redis، Prometheus و Grafana

```bash
docker compose -f deployments/docker/docker-compose.yml --profile observability up --build
# REST روی :8080، gRPC روی :9090، Prometheus روی :9091، Grafana روی :3000
```

### کوبرنیتیز با Helm

```bash
helm install rategate deployments/helm/rategate -n rategate --create-namespace \
  --set auth.apiKey="$(openssl rand -hex 24)" \
  --set auth.adminApiKey="$(openssl rand -hex 24)" \
  --set config.redis.addr=redis-master.redis:6379
```

این chart در هر تغییر روی یک کلاستر kind نصب و آزموده می‌شود، از جمله
اعمال یک سیاست جدید بدون ری‌استارت هیچ پادی. جزئیات در
[راهنمای استقرار](docs/DEPLOYMENT.md).

پیش از در دسترس قرار دادن سرور، `server.api_key` و `server.admin_api_key` را
روی دو مقدار تصادفی و متفاوت تنظیم کنید. اگر به همهٔ کلاینت‌ها اعتماد کامل
ندارید، `server.require_named_policies: true` را هم فعال کنید.

## استفاده به‌عنوان میان‌افزار Gin

```go
limiter := rategateclient.NewHTTPClient("http://rategate:8080",
    rategateclient.WithHTTPAPIKey(os.Getenv("RATEGATE_API_KEY")))

r := gin.Default()
r.Use(rategatemw.GinMiddleware(limiter, rategatemw.Options{
    KeyFunc:    func(req *http.Request) string { return "user:" + userID(req) },
    PolicyName: "default",
}))
```

پاسخ‌ها هدرهای `X-RateLimit-Limit`، `X-RateLimit-Remaining` و
`X-RateLimit-Reset` دارند و درخواست ردشده با کد `429` و هدر `Retry-After`
برمی‌گردد.

## مستندات

- [پیکربندی](docs/CONFIGURATION.md) · [مرجع API](docs/api-reference.md) · [مشخصات OpenAPI](api/openapi.yaml) · [استقرار](docs/DEPLOYMENT.md) · [معماری](docs/architecture.md)
- [بنچمارک‌ها](docs/benchmarks.md) · [سؤالات رایج](docs/FAQ.md) · [تغییرات](CHANGELOG.md)
- تصمیم‌های معماری: [ADR-0001](docs/adr/0001-why-token-bucket-default.md) ·
  [ADR-0002](docs/adr/0002-redis-lua-scripts.md) ·
  [ADR-0003](docs/adr/0003-redis-cluster-single-key-lua.md) ·
  [ADR-0004](docs/adr/0004-adaptive-aimd-limiter.md)

## مشارکت

Pull request پذیرفته می‌شود. پیش از شروع [`CONTRIBUTING.md`](CONTRIBUTING.md)
را بخوانید. آسیب‌پذیری‌های امنیتی را طبق [`SECURITY.md`](SECURITY.md) به‌صورت
خصوصی گزارش دهید.

## لایسنس

[Apache-2.0](LICENSE)
