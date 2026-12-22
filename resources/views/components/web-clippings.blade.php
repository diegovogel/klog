@props(['name' => 'clippings'])
@php($oldUrls = old($name))

<div class="form-group">
    <label class="form-label">Web Clippings</label>
    <div
        data-web-clippings
        data-url-check-url="{{ route('url-check') }}"
        class="web-clippings"
    >
        {{-- What was typed before a failed save: the script makes each a row again. --}}
        @foreach (is_array($oldUrls) ? $oldUrls : [] as $url)
            @if (is_string($url) && filled($url))
                <data value="{{ $url }}" data-web-clippings-old hidden></data>
            @endif
        @endforeach
        <div data-web-clippings-list class="web-clippings__list"></div>

        <button type="button" data-web-clippings-add class="web-clippings__add">
            + Add Clipping
        </button>
    </div>
    @error($name)
    <p class="form-error">{{ $message }}</p>
    @enderror
    @error($name . '.*')
    <p class="form-error">{{ $message }}</p>
    @enderror
</div>
