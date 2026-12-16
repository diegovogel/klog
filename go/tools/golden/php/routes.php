<?php

// routes.json: the route table of the booted app, which TestRoutes_Golden
// and TestPipeline_Order (go/internal/web) compare with the Go table
// (architecture 2.1, 2.2).
//
//   - "verbs": Router::$verbs, the order Laravel lists methods in (the 405
//     message and Allow header, 2.8).
//   - "routes": every route in registration order: name, methods, uri, the
//     middleware as Router::gatherRouteMiddleware returns it (aliases and
//     groups resolved, parameters kept, sorted by the middleware priority,
//     so the effective order), the action, the implicit model bindings
//     (parameter => model class) and the "where" constraints.
//
// The health route "up" is left out: Laravel registers it only when
// HEALTH_CHECK_ENABLED is true, an env() read the runner does not pin, and
// the Go table registers /up from its own setting (KLOG_HEALTH_CHECK).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Contracts\Http\Kernel;
use Illuminate\Contracts\Routing\UrlRoutable;
use Illuminate\Routing\Router;

return golden_script(function (): array {
    // Resolving the HTTP kernel registers the middleware aliases, groups
    // and priority (bootstrap/app.php) with the router.
    app(Kernel::class);
    $router = app(Router::class);

    $routes = [];
    foreach ($router->getRoutes()->getRoutes() as $route) {
        if ($route->uri() === 'up') {
            continue;
        }

        $bindings = [];
        foreach ($route->signatureParameters(['subClass' => UrlRoutable::class]) as $parameter) {
            $bindings[$parameter->getName()] = (string) $parameter->getType()?->getName();
        }

        $routes[] = [
            'name' => $route->getName(),
            'methods' => $route->methods(),
            'uri' => $route->uri(),
            'middleware' => array_values($router->gatherRouteMiddleware($route)),
            'action' => $route->getActionName(),
            'bindings' => (object) $bindings,
            'wheres' => (object) $route->wheres,
        ];
    }

    return [
        'verbs' => Router::$verbs,
        'routes' => $routes,
    ];
});
