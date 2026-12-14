import json,socket,os,base64,struct,sys,urllib.request
t=[x for x in json.load(urllib.request.urlopen('http://127.0.0.1:9333/json')) if x['type']=='page'][0]
u=t['webSocketDebuggerUrl'].split('9333',1)[1]
s=socket.create_connection(('127.0.0.1',9333))
s.send(('GET %s HTTP/1.1\r\nHost: 127.0.0.1:9333\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n'%(u,base64.b64encode(os.urandom(16)).decode())).encode())
s.recv(4096)
m=json.dumps({'id':1,'method':'Runtime.evaluate','params':{'expression':sys.argv[1],'returnByValue':True}}).encode()
k=os.urandom(4); h=b'\x81'+(bytes([0x80|len(m)]) if len(m)<126 else b'\xfe'+struct.pack('>H',len(m)))+k
s.send(h+bytes(b^k[i%4] for i,b in enumerate(m)))
d=s.recv(65536); n=d[1]&127; o=2
if n==126: o=4
print(json.loads(d[o:])['result']['result'].get('value'))
