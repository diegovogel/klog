@inject('assets', 'App\Services\AssetManifest')
<link rel="stylesheet" href="{{ $assets->url('css/app.css') }}">
<script type="module" src="{{ $assets->url('js/app.js') }}"></script>
