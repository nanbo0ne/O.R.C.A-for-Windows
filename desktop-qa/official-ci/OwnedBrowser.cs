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
    public long CatalogReads,CatalogDenials;
    public void EnableCatalog(string path){catalogCertificate=new X509Certificate2(path,"",X509KeyStorageFlags.UserKeySet);}
    public static bool CatalogAllowed(string method,string target){return method=="GET"&&target=="/v1/models";}
    void Catalog(TcpClient client,NetworkStream stream){
        var ok=Encoding.ASCII.GetBytes("HTTP/1.1 200 Connection Established\r\n\r\n");stream.Write(ok,0,ok.Length);
        using(var tls=new SslStream(stream,false)){
            tls.AuthenticateAsServer(catalogCertificate,false,System.Security.Authentication.SslProtocols.Tls12,false);
            tls.ReadTimeout=10000;tls.WriteTimeout=10000;
            var bytes=new List<byte>();
            while(bytes.Count<32768){int c=tls.ReadByte();if(c<0)return;bytes.Add((byte)c);int n=bytes.Count;
                if(n>=4&&bytes[n-4]==13&&bytes[n-3]==10&&bytes[n-2]==13&&bytes[n-1]==10)break;}
            var lines=Encoding.ASCII.GetString(bytes.ToArray()).Split(new[]{"\r\n"},StringSplitOptions.None);
            var first=lines[0].Split(' ');var headers=new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);bool valid=first.Length==3&&first[2]=="HTTP/1.1"&&(CatalogAllowed(first[0],first[1])||(AgentEnabled&&first[0]=="POST"&&first[1]=="/v1/chat/completions"));
            foreach(var line in lines.Skip(1).Where(x=>x!="")){int i=line.IndexOf(':');if(i<=0||char.IsWhiteSpace(line[0])||headers.ContainsKey(line.Substring(0,Math.Max(0,i)))){valid=false;continue;}headers[line.Substring(0,i)]=line.Substring(i+1).Trim();}
            string host,auth,length;
            valid=valid&&headers.TryGetValue("Host",out host)&&host=="router.aichat.diy"&&
                !headers.ContainsKey("Transfer-Encoding")&&(AgentEnabled||!headers.TryGetValue("Content-Length",out length)||length=="0")&&
                headers.TryGetValue("Authorization",out auth)&&auth.StartsWith("Bearer ",StringComparison.Ordinal)&&auth.Length<4096;
            if(!valid){Interlocked.Increment(ref CatalogDenials);var deny=Encoding.ASCII.GetBytes("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");tls.Write(deny,0,deny.Length);return;}
            var q=(HttpWebRequest)WebRequest.Create("https://router.aichat.diy"+first[1]);q.Proxy=null;q.Method=first[0];q.AllowAutoRedirect=false;q.Timeout=180000;q.ReadWriteTimeout=180000;
            q.Headers["Authorization"]=headers["Authorization"];q.Accept="application/json";
            if(first[0]=="POST"){
                int count; if(!headers.TryGetValue("Content-Length",out length)||!Int32.TryParse(length,out count)||count<1||count>262144)throw new Exception("BODY_BOUND");
                var body=new byte[count];int got=0;while(got<count){int n=tls.Read(body,got,count-got);if(n==0)throw new Exception("BODY_TRUNCATED");got+=n;}
                var value=new JavaScriptSerializer().Deserialize<Dictionary<string,object>>(Encoding.UTF8.GetString(body));
                if(!value.ContainsKey("model")||Convert.ToString(value["model"])!=ExpectedModel||Interlocked.Increment(ref ModelPosts)>3)throw new Exception("MODEL_REFUSED");
                q.ContentType="application/json";q.ContentLength=count;using(var output=q.GetRequestStream())output.Write(body,0,body.Length);
            }
            HttpWebResponse response;try{response=(HttpWebResponse)q.GetResponse();}catch(WebException ex){response=ex.Response as HttpWebResponse;if(response==null)throw;}
            using(response)using(var body=response.GetResponseStream())using(var output=new MemoryStream()){
                var buffer=new byte[8192];int n;while((n=body.Read(buffer,0,buffer.Length))>0){output.Write(buffer,0,n);if(output.Length>2097152)throw new Exception("CATALOG_BOUND");}
                var raw=output.ToArray();Interlocked.Increment(ref CatalogReads);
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
    public void Dispose(){stopping=true;if(proxy!=null)proxy.Stop();lock(connections)foreach(var c in connections)c.Close();}
}
