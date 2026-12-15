<?php

namespace App\Http\Middleware;

use Closure;
use Illuminate\Http\Request;
use Illuminate\Support\Str;
use Symfony\Component\HttpFoundation\Response;

/**
 * Resolve the `_method` form field into the request method, by the app's own rule.
 *
 * Symfony's override is turned off (AppServiceProvider) because it also reads the
 * `X-HTTP-Method-Override` header and the query string, accepts any verb (so
 * `_method=GET` routed a POST as a GET and skipped CSRF) and answers 400 to a value
 * that is not all letters. Here only a POST is overridden, only by a string `_method`
 * from a urlencoded or JSON body (never a multipart part: no form sends one there),
 * and only when the value, trimmed as TrimStrings trims and uppercased as Symfony
 * does, is PATCH, PUT or DELETE. Anything else leaves the request a POST. It runs as
 * global middleware, so before routing and CSRF, as Symfony's lazy override did.
 */
class OverrideHttpMethod
{
    /**
     * @var list<string>
     */
    private const OVERRIDABLE_METHODS = ['PATCH', 'PUT', 'DELETE'];

    /**
     * Handle an incoming request.
     *
     * @param  Closure(Request): (Response)  $next
     */
    public function handle(Request $request, Closure $next): Response
    {
        $method = $this->overriddenMethod($request);

        if ($method !== null) {
            $request->setMethod($method);
        }

        return $next($request);
    }

    /**
     * The method a POST's `_method` field asks for, or null when it asks for none the app accepts.
     */
    private function overriddenMethod(Request $request): ?string
    {
        if ($request->getRealMethod() !== 'POST') {
            return null;
        }

        $value = $this->bodyInput($request)['_method'] ?? null;

        if (! is_string($value)) {
            return null;
        }

        $method = strtoupper(Str::trim($value));

        return in_array($method, self::OVERRIDABLE_METHODS, true) ? $method : null;
    }

    /**
     * The parsed body when it is JSON or urlencoded, else nothing.
     *
     * The media type is read as PHP reads it to fill `$_POST`: lowercased and cut
     * at the first `;`, `,` or space.
     *
     * @return array<array-key, mixed>
     */
    private function bodyInput(Request $request): array
    {
        if ($request->isJson()) {
            return $request->json()->all();
        }

        $contentType = (string) $request->headers->get('Content-Type', '');
        $mediaType = strtolower(substr($contentType, 0, strcspn($contentType, '; ,')));

        return $mediaType === 'application/x-www-form-urlencoded' ? $request->request->all() : [];
    }
}
