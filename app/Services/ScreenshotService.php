<?php

namespace App\Services;

use RuntimeException;
use Spatie\Browsershot\Browsershot;

class ScreenshotService
{
    /** The largest screenshot kept */
    public const MAX_BYTES = 50 * 1024 * 1024;

    public function __construct(
        private PublicHttpClient $publicHttp,
        private ScreenshotProxy $proxy,
    ) {}

    /**
     * Check if the Browsershot package is installed and available.
     */
    public function isAvailable(): bool
    {
        return class_exists(Browsershot::class);
    }

    /**
     * Capture a screenshot of a URL and save it to a temporary file.
     *
     * With $refuseErrorPage, a page that answers 400 to 599 fails instead of
     * being captured. The proxy answers 502 for a plain-http site that is down.
     *
     * @return string Path to the temporary PNG file.
     *
     * @throws NonPublicUrlException If the URL is not http(s) on a public host, or the page reached one that isn't.
     * @throws \Throwable If screenshot capture fails, or the screenshot is over MAX_BYTES.
     */
    public function capture(string $url, bool $refuseErrorPage = false): string
    {
        $this->publicHttp->assertPublic($url);

        $tempPath = sys_get_temp_dir().'/'.uniqid('klog_screenshot_').'.png';

        try {
            $browser = $this->browsershot($url, $this->proxy->start());
            if ($refuseErrorPage) {
                $browser->preventUnsuccessfulResponse();
            }
            $browser->save($tempPath);
            $refusedDocuments = $this->proxy->refusedDocuments();
        } catch (\Throwable $e) {
            // A browser stopped part way (a timeout) can leave a partial file.
            @unlink($tempPath);

            // A navigation the proxy refused can fail the capture outright.
            $refusals = $this->proxy->refusals();
            throw $refusals === [] ? $e : new NonPublicUrlException(self::refusedMessage($refusals), previous: $e);
        } finally {
            $this->proxy->stop();
        }

        // The page went somewhere the proxy refused, so the screenshot shows the
        // refusal, not the page. A refused image or script leaves the page as
        // it is, only missing that piece.
        if ($refusedDocuments !== []) {
            @unlink($tempPath);

            throw new NonPublicUrlException(self::refusedMessage($refusedDocuments));
        }

        $size = filesize($tempPath);
        if ($size > self::MAX_BYTES) {
            @unlink($tempPath);

            throw new RuntimeException("The screenshot is {$size} bytes, more than the ".self::MAX_BYTES.' byte limit');
        }

        return $tempPath;
    }

    /**
     * The browser for one capture. Every request it makes goes through the
     * proxy, which reaches only public addresses: <-loopback> stops Chromium
     * from sending loopback and link-local addresses around the proxy, as it
     * does by default, and WebRTC may not send UDP outside it.
     */
    public function browsershot(string $url, string $proxyAddress): Browsershot
    {
        // Browsershot refuses a URL with non-ASCII characters, which the memory
        // form accepts. Only those are encoded: the rest goes as stored.
        $ascii = preg_replace_callback('/[^\x00-\x7F]+/', fn (array $match): string => rawurlencode($match[0]), $url);

        $browsershot = Browsershot::url($ascii)
            ->windowSize(1280, 960)
            ->fullPage()
            ->waitUntilNetworkIdle(false)
            ->userAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36')
            ->setProxyServer($proxyAddress)
            ->addChromiumArguments([
                'proxy-bypass-list' => '<-loopback>',
                'force-webrtc-ip-handling-policy' => 'disable_non_proxied_udp',
            ]);

        if (config('klog.screenshots.no_sandbox', true)) {
            $browsershot->setOption('args', ['--no-sandbox']);
        }

        return $browsershot
            ->setOption('addStyleTag', json_encode(['content' => self::overlayHidingCss()]))
            ->setOption('addScriptTag', json_encode(['content' => self::overlayDismissalScript()]))
            ->delay(1000);
    }

    /**
     * CSS that hides common cookie banners, consent overlays, and sticky bars.
     *
     * Applied as a blanket safety net — even if the JS dismissal script
     * successfully clicks a dismiss button, some overlays animate out slowly.
     */
    private static function overlayHidingCss(): string
    {
        return <<<'CSS'
        [class*="cookie" i],
        [id*="cookie" i],
        [class*="consent" i],
        [id*="consent" i],
        [class*="gdpr" i],
        [id*="gdpr" i],
        [class*="notice-bar" i],
        [class*="privacy-banner" i],
        [id*="privacy-banner" i],
        [class*="privacy-modal" i],
        [id*="privacy-modal" i],
        [class*="onetrust" i],
        [id*="onetrust" i],
        [id*="CybotCookiebot" i],
        [class*="CybotCookiebot" i],
        [id*="sp_message_container" i],
        [class*="evidon" i],
        [id*="evidon" i],
        [class*="truste" i],
        [id*="truste" i],
        [aria-label*="cookie" i],
        [aria-label*="consent" i],
        [aria-label*="privacy" i],
        [class*="cc-banner" i],
        [id*="cc-banner" i] {
            display: none !important;
            visibility: hidden !important;
        }
        CSS;
    }

    /**
     * JavaScript that attempts to dismiss cookie/consent overlays by clicking
     * common accept/dismiss buttons. Wrapped in try/catch so failures are silent.
     */
    private static function overlayDismissalScript(): string
    {
        return <<<'JS'
        (function() {
            try {
                // Phase 1: Try clicking common dismiss buttons by selector.
                const selectors = [
                    '[class*="cookie" i] button',
                    '[id*="cookie" i] button',
                    '[class*="consent" i] button',
                    '[id*="consent" i] button',
                    'button[class*="accept" i]',
                    'button[id*="accept" i]',
                    'a[class*="accept" i]',
                    '[class*="cookie" i] a',
                    'button[class*="agree" i]',
                    'button[class*="dismiss" i]',
                    'button[class*="close-banner" i]',
                    'button[aria-label*="accept" i]',
                    'button[aria-label*="dismiss" i]',
                    'button[aria-label*="close" i][aria-label*="cookie" i]',
                    '.onetrust-accept-btn-handler',
                    '#onetrust-accept-btn-handler',
                    '#CybotCookiebotDialogBodyLevelButtonLevelOptinAllowAll',
                    '[data-testid="cookie-policy-manage-dialog-btn-accept-all"]',
                ];

                let clicked = false;
                for (const selector of selectors) {
                    const el = document.querySelector(selector);
                    if (el && el.offsetParent !== null) {
                        el.click();
                        clicked = true;
                        break;
                    }
                }

                // Phase 2: If no selector matched, search by button text content.
                if (!clicked) {
                    const dismissTexts = [
                        'accept all', 'accept cookies', 'allow all', 'allow cookies',
                        'i agree', 'agree', 'got it', 'ok', 'okay',
                        'continue shopping', 'continue browsing', 'dismiss',
                        'deny non-essential', 'reject all', 'deny all',
                        'close', 'no thanks',
                    ];
                    const buttons = document.querySelectorAll('button, a[role="button"], [role="button"]');
                    for (const btn of buttons) {
                        const text = (btn.textContent || '').trim().toLowerCase();
                        if (text && dismissTexts.some(d => text === d || text.startsWith(d))) {
                            if (btn.offsetParent !== null) {
                                btn.click();
                                break;
                            }
                        }
                    }
                }

                // Phase 3: Remove any remaining fixed/sticky overlays that cover the viewport.
                document.querySelectorAll('div, section, aside').forEach(el => {
                    const style = window.getComputedStyle(el);
                    if ((style.position === 'fixed' || style.position === 'sticky') && parseFloat(style.zIndex) > 999) {
                        const rect = el.getBoundingClientRect();
                        if (rect.width > window.innerWidth * 0.5 || rect.height > window.innerHeight * 0.3) {
                            el.remove();
                        }
                    }
                });
            } catch (e) {
                // Silent — overlay dismissal is best-effort.
            }
        })();
        JS;
    }

    /**
     * Test the screenshot pipeline by rendering a simple HTML page.
     *
     * @throws \Throwable If the pipeline is broken (Chromium missing, etc.).
     */
    public function testPipeline(): bool
    {
        $tempPath = sys_get_temp_dir().'/'.uniqid('klog_test_').'.png';

        try {
            Browsershot::html('<html><body><h1>Klog Screenshot Test</h1></body></html>')
                ->save($tempPath);

            $result = file_exists($tempPath) && filesize($tempPath) > 0;

            @unlink($tempPath);

            return $result;
        } catch (\Throwable $e) {
            @unlink($tempPath);

            throw $e;
        }
    }

    /**
     * @param  array<int, string>  $hosts
     */
    private static function refusedMessage(array $hosts): string
    {
        return 'The page reached a non-public address: '.implode(', ', array_unique($hosts));
    }
}
