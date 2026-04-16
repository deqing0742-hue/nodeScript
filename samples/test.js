async function test() {
    let req = await fetch("http://www.baidu.com");
    let text = await req.text();
    console.log(text)
}
test();