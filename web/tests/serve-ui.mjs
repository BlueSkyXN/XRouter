// 只在回环地址提供本地构建的静态页面。API 由浏览器测试截获，本进程不连接业务服务。
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';

const server = createServer(async (request, response) => {
  const path = new URL(request.url, 'http://127.0.0.1').pathname;
  const consoleMode = path.startsWith('/console/');
  const root = new URL(consoleMode ? '../console/dist/' : '../../platform/ui/', import.meta.url);
  const asset = path.match(/^\/(?:console\/)?assets\/([\w.-]+\.(js|css))$/);
  if (request.method !== 'GET' || /\/(api|v1)\//.test(path)) {
    response.writeHead(404, { 'Content-Type': 'application/json' }).end('{"error":"此测试服务无 API"}');
    return;
  }
  try {
    const data = await readFile(new URL(asset ? 'assets/' + asset[1] : 'index.html', root));
    response.writeHead(200, { 'Content-Type': asset ? (asset[2] === 'js' ? 'text/javascript' : 'text/css') : 'text/html' });
    response.end(data);
  } catch { response.writeHead(404).end(); }
});
server.listen(0, '127.0.0.1', () => console.log('http://127.0.0.1:' + server.address().port));
