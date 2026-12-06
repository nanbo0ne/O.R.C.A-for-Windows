using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Threading;
using System.Web.Script.Serialization;
using Microsoft.Win32;
using System.Net.Security;
using System.Security.Cryptography.X509Certificates;

// Disposable hosted Windows session only. CONNECT bytes are never logged/read as HTTP.
class OwnedBrowser : IDisposable {
    TcpListener proxy; Thread accept; volatile bool stopping;
    List<TcpClient> connections=new List<TcpClient>();
    public int DebugPort,ProxyPort; public long LoginTunnels,DeniedTunnels;
    public Process Browser;
    X509Certificate2 catalogCertificate;
    public bool AgentEnabled;
    public string ExpectedModel;
    public int ModelPosts;
    public TrialGuard Guard;
    public long ModelDenied;
    public bool SyntheticOnly, SyntheticApproved;
    public byte[] SyntheticCapturedBody;
    public SyntheticExchange Exchange;
    public string SyntheticFailure;
    public BrokerGate Broker;
    public long CatalogReads,CatalogDenials;
    public void EnableCatalog(string path){catalogCertificate=new X509Certificate2(path,"",X509KeyStorageFlags.UserKeySet);}
    public static bool CatalogAllowed(string method,string target){return method=="GET"&&target=="/v1/models";}
    void Synthetic(TcpClient client,NetworkStream stream,bool login){
        var ok=Encoding.ASCII.GetBytes("HTTP/1.1 200 Connection Established\r\n\r\n");stream.Write(ok,0,ok.Length);
        using(var tls=new SslStream(stream,false)){
            tls.AuthenticateAsServer(catalogCertificate,false,System.Security.Authentication.SslProtocols.Tls12,false);
            tls.ReadTimeout=10000;var header=new List<byte>();
            while(header.Count<32768){int b=tls.ReadByte();if(b<0)return;header.Add((byte)b);int n=header.Count;if(n>=4&&header[n-4]==13&&header[n-3]==10&&header[n-2]==13&&header[n-1]==10)break;}
            var lines=Encoding.ASCII.GetString(header.ToArray()).Split(new[]{"\r\n"},StringSplitOptions.None);
            var first=lines[0].Split(' ');int size=0;
            foreach(var line in lines){if(line.StartsWith("Content-Length:",StringComparison.OrdinalIgnoreCase))Int32.TryParse(line.Substring(15).Trim(),out size);}
            if(size<0||size>262144)return;var captured=new byte[size];for(int n=0;n<size;n++){int b=tls.ReadByte();if(b<0)return;captured[n]=(byte)b;}
            string body="{}";int status=403;string contentType="application/json";
            if(login){
                Interlocked.Increment(ref LoginTunnels);
                if(first.Length==3&&first[0]=="POST"&&first[1]=="/api/app/device"){
                    status=200;body="{\"device\":\"synthetic-device\",\"code\":\"ABCD-EFGH\",\"verifyUrl\":\"https://login.aichat.diy/desktop?code=ABCD-EFGH\",\"verify\":\"https://login.aichat.diy/desktop?code=ABCD-EFGH\",\"expiresIn\":600}";
                }else if(first.Length==3&&first[0]=="POST"&&first[1]=="/api/app/device/poll"){
                    status=200;body=SyntheticApproved?"{\"status\":\"approved\",\"name\":\"synthetic-account\",\"email\":\"qa@example.invalid\",\"baseUrl\":\"https://router.aichat.diy/v1\",\"apiKey\":\"synthetic-only-not-a-real-key\"}":"{\"status\":\"pending\"}";
                }else if(first.Length==3&&first[0]=="GET"&&first[1]=="/desktop?code=ABCD-EFGH"){
                    status=200;body="Synthetic offline device approval";
                }
            }else if(first.Length==3&&CatalogAllowed(first[0],first[1])){
                Interlocked.Increment(ref CatalogReads);status=200;body="{\"data\":[{\"id\":\"lens-main\",\"display_name\":\"Synthetic Qwen local\",\"generation\":901,\"context_length\":4096,\"vision\":false}]}";
            }else if(first.Length==3&&first[0]=="POST"&&first[1]=="/v1/chat/completions"){
                Interlocked.Increment(ref ModelPosts);
                string scripted=null;
                try{
                    if(Broker!=null){
                        var reply=Broker.Forward(captured,"synthetic-only-not-a-real-key",(wire,idem)=>{
                            var text=Exchange.Reply(wire);
                            if(text==null)throw new InvalidOperationException("BROKER_SCRIPT_NOT_MATCHED");
                            return Tuple.Create(200,idem,Encoding.UTF8.GetBytes(text));
                        });
                        scripted=Encoding.UTF8.GetString(reply);
                    }else scripted=Exchange==null?null:Exchange.Reply(captured);
                }
                catch(ArgumentException){Interlocked.Increment(ref ModelDenied);}
                catch(InvalidOperationException error){SyntheticFailure=error.Message;}
                catch{SyntheticFailure="SYNTHETIC_PARSE_FAILURE";}
                if(scripted!=null){SyntheticCapturedBody=captured;status=200;body=scripted;contentType="text/event-stream";}
                else {Interlocked.Increment(ref ModelDenied);status=400;body="{\"error\":{\"message\":\"Auxiliary request refused; synthetic peer only\"}}";}
            }
            if(status==403)Interlocked.Increment(ref CatalogDenials);
            var raw=Encoding.UTF8.GetBytes(body);var response=Encoding.ASCII.GetBytes("HTTP/1.1 "+status+" Response\r\nContent-Type: "+contentType+"\r\nContent-Length: "+raw.Length+"\r\nConnection: close\r\n\r\n");tls.Write(response,0,response.Length);tls.Write(raw,0,raw.Length);
        }
    }
    void Catalog(TcpClient client,NetworkStream stream){
        var ok=Encoding.ASCII.GetBytes("HTTP/1.1 200 Connection Established\r\n\r\n");stream.Write(ok,0,ok.Length);
        using(var tls=new SslStream(stream,false)){
            tls.AuthenticateAsServer(catalogCertificate,false,System.Security.Authentication.SslProtocols.Tls12,false);
            tls.ReadTimeout=10000;tls.WriteTimeout=10000;
            var bytes=new List<byte>();
            while(bytes.Count<32768){int c=tls.ReadByte();if(c<0)return;bytes.Add((byte)c);int n=bytes.Count;
                if(n>=4&&bytes[n-4]==13&&bytes[n-3]==10&&bytes[n-2]==13&&bytes[n-1]==10)break;}
            var lines=Encoding.ASCII.GetString(bytes.ToArray()).Split(new[]{"\r\n"},StringSplitOptions.None);
            var first=lines[0].Split(' ');var headers=new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);bool valid=first.Length==3&&first[2]=="HTTP/1.1"&&(CatalogAllowed(first[0],first[1])||((AgentEnabled||Broker!=null)&&first[0]=="POST"&&first[1]=="/v1/chat/completions"));
            foreach(var line in lines.Skip(1).Where(x=>x!="")){int i=line.IndexOf(':');if(i<=0||char.IsWhiteSpace(line[0])||headers.ContainsKey(line.Substring(0,Math.Max(0,i)))){valid=false;continue;}headers[line.Substring(0,i)]=line.Substring(i+1).Trim();}
            string host,auth,length;
            valid=valid&&headers.TryGetValue("Host",out host)&&host=="router.aichat.diy"&&
                !headers.ContainsKey("Transfer-Encoding")&&(AgentEnabled||Broker!=null||!headers.TryGetValue("Content-Length",out length)||length=="0")&&
                headers.TryGetValue("Authorization",out auth)&&auth.StartsWith("Bearer ",StringComparison.Ordinal)&&auth.Length<4096;
            if(!valid){Interlocked.Increment(ref CatalogDenials);var deny=Encoding.ASCII.GetBytes("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");tls.Write(deny,0,deny.Length);return;}
            var q=(HttpWebRequest)WebRequest.Create("https://router.aichat.diy"+first[1]);q.Proxy=null;q.Method=first[0];q.AllowAutoRedirect=false;q.Timeout=180000;q.ReadWriteTimeout=180000;
            q.Headers["Authorization"]=headers["Authorization"];q.Accept="application/json";
            if(first[0]=="POST"){
                if(Broker!=null){
                    int size; if(!headers.TryGetValue("Content-Length",out length)||!Int32.TryParse(length,out size)||size<1||size>262144)throw new Exception("BROKER_BODY_BOUND");
                    byte[] captured=new byte[size];int offset=0;
                    while(offset<size){int n=tls.Read(captured,offset,size-offset);if(n==0)throw new Exception("BROKER_TRUNCATED");offset+=n;}
                    var answer=Broker.Forward(captured,headers["Authorization"].Substring(7),(wire,idem)=>{
                        var proof=(HttpWebRequest)WebRequest.Create("https://router.aichat.diy/v1/models");proof.Proxy=null;proof.AllowAutoRedirect=false;proof.Timeout=8000;
                        proof.Headers["Authorization"]=headers["Authorization"];
                        using(var proofResponse=proof.GetResponse())using(var reader=new StreamReader(proofResponse.GetResponseStream())){
                            var bounded=new char[2097153];int chars=reader.ReadBlock(bounded,0,bounded.Length);
                            if(chars==bounded.Length)throw new InvalidOperationException("BROKER_CATALOG_BOUND");
                            var catalog=new JavaScriptSerializer().Deserialize<Dictionary<string,object>>(new string(bounded,0,chars));
                            string model=Convert.ToString(new JavaScriptSerializer().Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(wire))["model"]);
                            var rows=((System.Collections.IEnumerable)catalog["data"]).Cast<Dictionary<string,object>>().Where(row=>Convert.ToString(row["id"])==model).ToList();
                            if(rows.Count!=1||!rows[0].ContainsKey("generation")||Convert.ToInt64(rows[0]["generation"])!=Broker.Generation)throw new InvalidOperationException("BROKER_DISPATCH_GENERATION_UNPROVEN");
                        }
                        if(DateTimeOffset.UtcNow.ToUnixTimeSeconds()>=Broker.SendBefore)throw new InvalidOperationException("BROKER_SEND_EXPIRED_AFTER_PROOF");
                        q.Headers["Idempotency-Key"]=idem;q.ContentType="application/json";q.ContentLength=wire.Length;
                        // No retry or redirect: any ambiguous dispatch stops this run.
                        Interlocked.Increment(ref ModelPosts);
                        using(var target=q.GetRequestStream())target.Write(wire,0,wire.Length);
                        HttpWebResponse r;try{r=(HttpWebResponse)q.GetResponse();}catch(WebException ex){r=ex.Response as HttpWebResponse;if(r==null)throw;}
                        using(r)using(var source=r.GetResponseStream())using(var output=new MemoryStream()){
                            var buf=new byte[8192];int n;while((n=source.Read(buf,0,buf.Length))>0){output.Write(buf,0,n);if(output.Length>2097152)throw new Exception("BROKER_RESPONSE_BOUND");}
                            return Tuple.Create((int)r.StatusCode,r.Headers["X-Request-Id"]??"",output.ToArray());
                        }
                    });
                    var prefix=Encoding.ASCII.GetBytes("HTTP/1.1 200 Response\r\nContent-Type: text/event-stream\r\nContent-Length: "+answer.Length+"\r\nConnection: close\r\n\r\n");tls.Write(prefix,0,prefix.Length);tls.Write(answer,0,answer.Length);return;
                }
                // The historical full-context hold is not an exact input quote.
                // No real request may use it while the local count/settlement
                // transport is not wired into this hosted runner.
                throw new InvalidOperationException("EXACT_LOCAL_QUOTE_TRANSPORT_NOT_ATTACHED");
#pragma warning disable 162
                int count; if(!headers.TryGetValue("Content-Length",out length)||!Int32.TryParse(length,out count)||count<1||count>262144)throw new Exception("BODY_BOUND");
                var body=new byte[count];int got=0;while(got<count){int n=tls.Read(body,got,count-got);if(n==0)throw new Exception("BODY_TRUNCATED");got+=n;}
                var value=new JavaScriptSerializer().Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(body));
                if(!value.ContainsKey("model")||Convert.ToString(value["model"])!=ExpectedModel||Guard==null){Interlocked.Increment(ref ModelDenied);throw new Exception("MODEL_REFUSED");}
                // Recheck authenticated catalog before EVERY forwarded model request.
                var check=(HttpWebRequest)WebRequest.Create("https://router.aichat.diy/v1/models");check.Proxy=null;check.AllowAutoRedirect=false;check.Timeout=10000;
                check.Headers["Authorization"]=headers["Authorization"];
                using(var catalogResponse=check.GetResponse())using(var reader=new StreamReader(catalogResponse.GetResponseStream())){
                    var bounded=new char[2097153];int countRead=reader.ReadBlock(bounded,0,bounded.Length);if(countRead==bounded.Length)throw new Exception("CATALOG_BOUND");
                    var data=new JavaScriptSerializer().Deserialize<Dictionary<string,object>>(new string(bounded,0,countRead));
                    var models=((System.Collections.IEnumerable)data["data"]).Cast<Dictionary<string,object>>().Where(x=>Convert.ToString(x["id"])==ExpectedModel).ToList();
                    if(models.Count!=1||!Guard.Reserve(DateTimeOffset.UtcNow.ToUnixTimeSeconds(),Convert.ToInt64(models[0]["generation"]),Convert.ToString(models[0]["display_name"]),Convert.ToInt32(models[0]["context_length"]))){Interlocked.Increment(ref ModelDenied);throw new Exception("TRIAL_LIMIT_REFUSED");}
                }
                if(value.ContainsKey("max_completion_tokens"))throw new Exception("AMBIGUOUS_OUTPUT_LIMIT");
                value["max_tokens"]=Guard.MaxOutput;
                body=Encoding.UTF8.GetBytes(new JavaScriptSerializer().Serialize(value));count=body.Length;
                Interlocked.Increment(ref ModelPosts);
                q.ContentType="application/json";q.ContentLength=count;using(var output=q.GetRequestStream())output.Write(body,0,body.Length);
#pragma warning restore 162
            }
            HttpWebResponse response;try{response=(HttpWebResponse)q.GetResponse();}catch(WebException ex){response=ex.Response as HttpWebResponse;if(response==null)throw;}
            using(response)using(var body=response.GetResponseStream())using(var output=new MemoryStream()){
                var buffer=new byte[8192];int n;while((n=body.Read(buffer,0,buffer.Length))>0){output.Write(buffer,0,n);if(output.Length>2097152)throw new Exception("CATALOG_BOUND");}
                var raw=output.ToArray();if(first[0]=="GET")Interlocked.Increment(ref CatalogReads);
                var type=first[0]=="POST"?"text/event-stream":"application/json";
                var prefix=Encoding.ASCII.GetBytes("HTTP/1.1 "+(int)response.StatusCode+" Response\r\nContent-Type: "+type+"\r\nContent-Length: "+raw.Length+"\r\nConnection: close\r\n\r\n");tls.Write(prefix,0,prefix.Length);tls.Write(raw,0,raw.Length);
            }
        }
    }
    public static bool Allowed(string target){return target=="login.aichat.diy:443";}
    public static bool ExactDesktop(string raw){
        Uri u;
        return Uri.TryCreate(raw,UriKind.Absolute,out u)&&u.Scheme=="https"&&u.Host=="login.aichat.diy"&&u.IsDefaultPort&&u.UserInfo==""&&u.Fragment==""&&u.AbsolutePath=="/desktop"&&
            System.Text.RegularExpressions.Regex.IsMatch(raw,@"^https://login\.aichat\.diy/desktop\?code=[A-Z2-9]{4}-[A-Z2-9]{4}$");
    }
    static int FreePort(){var t=new TcpListener(IPAddress.Loopback,0);t.Start();int p=((IPEndPoint)t.LocalEndpoint).Port;t.Stop();return p;}
    void Handle(object value){
        var client=(TcpClient)value;
        try{client.ReceiveTimeout=5000;var stream=client.GetStream();var bytes=new List<byte>();
            while(bytes.Count<8192){int c=stream.ReadByte();if(c<0)return;bytes.Add((byte)c);int n=bytes.Count;
                if(n>=4&&bytes[n-4]==13&&bytes[n-3]==10&&bytes[n-2]==13&&bytes[n-1]==10)break;}
            var line=Encoding.ASCII.GetString(bytes.ToArray()).Split('\n')[0].TrimEnd('\r').Split(' ');
            if(SyntheticOnly){
                if(line.Length==3&&line[0]=="CONNECT"&&(line[1]=="login.aichat.diy:443"||line[1]=="router.aichat.diy:443"))Synthetic(client,stream,line[1]=="login.aichat.diy:443");
                else Interlocked.Increment(ref DeniedTunnels);
                return;
            }
            if(line.Length==3&&line[0]=="CONNECT"&&line[1]=="router.aichat.diy:443"&&catalogCertificate!=null){Catalog(client,stream);return;}
            if(line.Length!=3||line[0]!="CONNECT"||!Allowed(line[1])){
                Interlocked.Increment(ref DeniedTunnels);var deny=Encoding.ASCII.GetBytes("HTTP/1.1 403 Denied\r\nConnection: close\r\n\r\n");stream.Write(deny,0,deny.Length);return;
            }
            var upstream=new TcpClient();lock(connections)connections.Add(upstream);
            try{var op=upstream.BeginConnect("login.aichat.diy",443,null,null);if(!op.AsyncWaitHandle.WaitOne(8000))return;upstream.EndConnect(op);
                Interlocked.Increment(ref LoginTunnels);var remote=upstream.GetStream();var ok=Encoding.ASCII.GetBytes("HTTP/1.1 200 Connection Established\r\n\r\n");stream.Write(ok,0,ok.Length);client.ReceiveTimeout=0;
                var back=new Thread(()=>{try{remote.CopyTo(stream);}catch{}finally{client.Close();}});back.IsBackground=true;back.Start();stream.CopyTo(remote);
            }finally{upstream.Close();}
        }catch{}finally{client.Close();}
    }
    public void Start(string root){
        if(Environment.GetEnvironmentVariable("GITHUB_ACTIONS")!="true")throw new Exception("DISPOSABLE_RUNNER_REQUIRED");
        proxy=new TcpListener(IPAddress.Loopback,0);proxy.Start();ProxyPort=((IPEndPoint)proxy.LocalEndpoint).Port;
        accept=new Thread(()=>{while(!stopping){try{var c=proxy.AcceptTcpClient();lock(connections)connections.Add(c);ThreadPool.QueueUserWorkItem(Handle,c);}catch{if(stopping)return;}}});accept.IsBackground=true;accept.Start();
        DebugPort=FreePort();
        // This process refuses non-hosted execution before changing disposable HKCU.
        using(var policy=Registry.CurrentUser.CreateSubKey(@"Software\Policies\Microsoft\Edge")){
            policy.SetValue("RemoteDebuggingAllowed",1,RegistryValueKind.DWord);
            policy.SetValue("UserDataDir",Path.Combine(root,"private","edge-profile"),RegistryValueKind.String);
        }
        string edge=Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.ProgramFilesX86),@"Microsoft\Edge\Application\msedge.exe");
        if(!File.Exists(edge))throw new Exception("EDGE_NOT_INSTALLED");
        var p=new ProcessStartInfo(edge,"--remote-debugging-address=127.0.0.1 --remote-debugging-port="+DebugPort+" --no-first-run --no-default-browser-check --disable-background-networking --disable-component-update --disable-sync --proxy-server=http://127.0.0.1:"+ProxyPort+" --proxy-bypass-list=<-loopback> about:blank");
        p.UseShellExecute=false;Browser=Process.Start(p);
    }
    public string[] Pages(){
        var q=(HttpWebRequest)WebRequest.Create("http://127.0.0.1:"+DebugPort+"/json/list");q.Proxy=null;q.Timeout=2000;
        using(var r=q.GetResponse())using(var reader=new StreamReader(r.GetResponseStream())){
            char[] buffer=new char[262145];int n=reader.ReadBlock(buffer,0,buffer.Length);if(n==buffer.Length)throw new Exception("CDP_BOUND");
            var rows=new JavaScriptSerializer().Deserialize<object[]>(new string(buffer,0,n));
            return rows.Cast<Dictionary<string,object>>().Where(x=>Convert.ToString(x["type"])=="page").Select(x=>Convert.ToString(x["url"])).ToArray();
        }
    }
    public void Dispose(){stopping=true;if(proxy!=null)proxy.Stop();lock(connections)foreach(var c in connections)c.Close();if(Broker!=null)Broker.Dispose();}
}
