#!/usr/bin/env python3
"""Loopback-only deterministic teaching provider; no external services or model calls."""
import argparse
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    def send_json(self, status, payload):
        data = json.dumps(payload, ensure_ascii=False).encode('utf-8')
        self.send_response(status)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass  # A race winner may cancel other attempts.

    def do_GET(self):
        if self.path == '/healthz':
            self.send_json(200, {'ok': True, 'mock': True})
        else:
            self.send_json(404, {'error': {'message': 'mock route not found'}})

    def do_POST(self):
        try:
            size = int(self.headers.get('Content-Length', '0'))
            if not 0 < size <= 2 * 1024 * 1024:
                self.send_json(413, {'error': {'message': 'invalid/oversized mock request'}})
                return
            body = json.loads(self.rfile.read(size))
            if not isinstance(body, dict):
                raise ValueError('expected JSON object')
        except (ValueError, UnicodeError) as exc:
            self.send_json(400, {'error': {'message': str(exc)}})
            return
        if self.path not in ('/v1/chat/completions', '/v1/responses'):
            self.send_json(404, {'error': {'message': 'unsupported mock endpoint'}})
            return
        if body.get('stream'):
            self.send_json(400, {'error': {'message': 'teaching mock only supports stream=false'}})
            return
        model = body.get('model', 'unknown')
        content = '本地模拟输出：展示请求路径，不评判真实模型能力。'
        if model == 'judge':
            content = json.dumps({'pass': True, 'target': 'deep', 'confidence': .9,
                                  'scores': {'deep': .9, 'fast': .5}, 'reason': 'deterministic mock'})
        elif model == 'deep':
            content += ' 这是用于综合与择优演练的较长固定文本。'
        if self.path == '/v1/responses':
            self.send_json(200, {'id': 'resp-mock', 'object': 'response', 'status': 'completed',
                                'model': model, 'output': [{'id': 'msg-mock', 'type': 'message',
                                'role': 'assistant', 'status': 'completed', 'content': [
                                {'type': 'output_text', 'text': content, 'annotations': []}]}],
                                'usage': {'input_tokens': 10, 'output_tokens': 20, 'total_tokens': 30}})
        else:
            self.send_json(200, {'id': 'chatcmpl-mock', 'object': 'chat.completion', 'created': 0,
                                'model': model, 'choices': [{'index': 0, 'finish_reason': 'stop',
                                'message': {'role': 'assistant', 'content': content}}],
                                'usage': {'prompt_tokens': 10, 'completion_tokens': 20, 'total_tokens': 30}})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=18090)
    args = parser.parse_args()
    if not 0 <= args.port <= 65535:
        parser.error('port must be 0..65535')
    server = ThreadingHTTPServer(('127.0.0.1', args.port), Handler)
    print(f'Mock only: http://127.0.0.1:{server.server_port}/v1 (Ctrl-C to stop)', flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == '__main__':
    main()
