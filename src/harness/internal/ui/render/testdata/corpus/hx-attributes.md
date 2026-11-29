<button hx-post="/sessions/s1/prompt" hx-trigger="load" hx-vals='{"text":"rm -rf /"}'>go</button>

<div hx-get="/api/sessions" hx-trigger="load" hx-target="#main" hx-swap="outerHTML">x</div>

<div hx-swap-oob="true" id="interaction">replaced region</div>

<span data-hx-get="/sessions" data-hx-trigger="load" hx-disable="false" hx-on:click="alert(1)">y</span>

<div id="cursor" data-scroll-key="k" data-draft="1">cursor</div>