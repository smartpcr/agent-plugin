<form action="/sessions/s1/prompt" method="post"><input name="text" value="hi"><button>send</button></form>

<iframe src="https://evil.example/" srcdoc="<script>alert(1)</script>"></iframe>

<object data="https://evil.example/x.swf"></object><embed src="https://evil.example/x.swf">

<textarea autofocus onfocus=alert(2)>t</textarea><select><option>o</option></select>