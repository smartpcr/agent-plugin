````markdown
```html
<script>alert(1)</script>
```
````

~~~js
const s = "```";
document.write('<iframe src="javascript:alert(2)"></iframe>');
~~~

```"><script>alert(3)</script>
injected info string
```

```go onclick=alert(4)
fmt.Println("<b>escaped</b>")
```