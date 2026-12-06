using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.IO.Compression;
using System.Linq;
using System.Net;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading;
using System.Web.Script.Serialization;
using System.Windows.Automation;
using Microsoft.Win32;

// This is a CI-only external UI harness. Never injects code or writes auth state.
class QaDriver {
    [DllImport("user32.dll")] static extern bool SetProcessDPIAware();
    static JavaScriptSerializer Json=new JavaScriptSerializer { MaxJsonLength=2097152 };
    static Dictionary<string,object> C;
    static string Root,Pub,Run,Attempt,Repo,Version,Challenge,AccountUiHash;
    static Process App;
    static IntPtr Job;
    static RSA PublicKey;
    static OwnedBrowser BrowserProbe;
    static HashSet<int> InitialEdges=new HashSet<int>();
    static HashSet<string> UsedSignals=new HashSet<string>();
    static DateTime End=DateTime.UtcNow.AddMinutes(21);
    static bool Sent,LoggedIn,LoggedOut;
    static volatile string Phase="START";
    static volatile bool Finished;
    static Dictionary<string,object> Receipt=new Dictionary<string,object>();
    static byte[] Bytes(string s){return Encoding.UTF8.GetBytes(s);}
    static string B64(byte[] b){return Convert.ToBase64String(b);}
    static string Sha(byte[] b){using(var h=SHA256.Create())return BitConverter.ToString(h.ComputeHash(b)).Replace("-","").ToLowerInvariant();}
    static string Hex(int n){var b=new byte[n];using(var r=RandomNumberGenerator.Create())r.GetBytes(b);return BitConverter.ToString(b).Replace("-","").ToLowerInvariant();}
    static Dictionary<string,object> Obj(string s){return Json.Deserialize<Dictionary<string,object>>(s);}
    static string S(Dictionary<string,object> d,string k){return Convert.ToString(d[k]);}
    static long Epoch(){return (long)(DateTime.UtcNow-new DateTime(1970,1,1)).TotalSeconds;}
    static void Require(bool ok,string code){if(!ok)throw new Exception(code);}
    static void Save(string path,object value){
        string temporary=path+"."+Guid.NewGuid().ToString("N")+".tmp";
        File.WriteAllText(temporary,Json.Serialize(value),new UTF8Encoding(false));
        if(File.Exists(path))File.Delete(path);
        File.Move(temporary,path);
    }
    static void Event(string code){File.AppendAllText(Path.Combine(Pub,"events.jsonl"),Json.Serialize(new { code=code,time=DateTime.UtcNow.ToString("o") })+"\n");}
    static void Enter(string code){Phase=code;Event(code);}
    static void Bound(){Require(DateTime.UtcNow<End,"RUN_DEADLINE");if(App!=null)Require(!App.HasExited,"APP_EXITED");}

    [StructLayout(LayoutKind.Sequential)] struct STARTUPINFO { public int cb; public string reserved,desktop,title; public int x,y,cx,cy,xchars,ychars,fill,flags; public short show,reserved2; public IntPtr reservedPtr,input,output,error; }
    [StructLayout(LayoutKind.Sequential)] struct PI { public IntPtr process,thread; public int pid,tid; }
    [StructLayout(LayoutKind.Sequential)] struct BASIC { public long a,b; public uint flags; public UIntPtr min,max; public uint active; public UIntPtr affinity; public uint priority,scheduling; }
    [StructLayout(LayoutKind.Sequential)] struct IO { public ulong a,b,c,d,e,f; }
    [StructLayout(LayoutKind.Sequential)] struct EXTENDED { public BASIC basic;public IO io;public UIntPtr a,b,c,d; }
    [DllImport("kernel32.dll",CharSet=CharSet.Unicode,SetLastError=true)] static extern bool CreateProcess(string app,StringBuilder cmd,IntPtr a,IntPtr b,bool inherit,uint flags,IntPtr env,string cwd,ref STARTUPINFO si,out PI pi);
    [DllImport("kernel32.dll")] static extern IntPtr CreateJobObject(IntPtr a,string b);
    [DllImport("kernel32.dll")] static extern bool SetInformationJobObject(IntPtr j,int kind,ref EXTENDED value,int size);
    [DllImport("kernel32.dll")] static extern bool AssignProcessToJobObject(IntPtr j,IntPtr p);
    [DllImport("kernel32.dll")] static extern uint ResumeThread(IntPtr p);
    [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr p);
    [DllImport("kernel32.dll")] static extern bool TerminateProcess(IntPtr p,uint c);
    [DllImport("kernel32.dll")] static extern bool TerminateJobObject(IntPtr p,uint c);
    [DllImport("user32.dll")] static extern IntPtr OpenInputDesktop(uint flags,bool inherit,uint access);
    [DllImport("user32.dll")] static extern bool CloseDesktop(IntPtr h);
    [DllImport("user32.dll")] static extern bool SetForegroundWindow(IntPtr h);
    [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h,out uint pid);
    [DllImport("kernel32.dll")] static extern uint GetCurrentThreadId();
    [DllImport("user32.dll")] static extern bool AttachThreadInput(uint a,uint b,bool attach);
    [DllImport("user32.dll")] static extern bool ShowWindow(IntPtr h,int command);
    [StructLayout(LayoutKind.Sequential)] struct RECT {public int left,top,right,bottom;}
    [DllImport("user32.dll")] static extern bool GetWindowRect(IntPtr h,out RECT rect);
    [DllImport("user32.dll")] static extern bool SetCursorPos(int x,int y);
    [DllImport("user32.dll")] static extern void mouse_event(uint f,uint x,uint y,uint d,UIntPtr e);
    [DllImport("user32.dll")] static extern uint SendInput(uint n,INPUT[] i,int size);
    [StructLayout(LayoutKind.Sequential)] struct INPUT {public uint type;public UNION u;}
    [StructLayout(LayoutKind.Explicit)] struct UNION {[FieldOffset(0)]public KEY key;[FieldOffset(0)]public MOUSE mouse;}
    [StructLayout(LayoutKind.Sequential)] struct KEY {public ushort vk,scan;public uint flags,time;public UIntPtr extra;}
    [StructLayout(LayoutKind.Sequential)] struct MOUSE {public int x,y;public uint data,flags,time;public UIntPtr extra;}
    static void Key(ushort key,bool up){SendInput(1,new[]{new INPUT{type=1,u=new UNION{key=new KEY{vk=key,flags=up?2U:0U}}}},Marshal.SizeOf(typeof(INPUT)));}
    static void Press(ushort key){Key(key,false);Key(key,true);}
    static void Type(string text){foreach(char c in text){
        var down=new INPUT{type=1,u=new UNION{key=new KEY{scan=c,flags=4}}};
        var up=new INPUT{type=1,u=new UNION{key=new KEY{scan=c,flags=6}}};
        Require(SendInput(2,new[]{down,up},Marshal.SizeOf(typeof(INPUT)))==2,"INPUT_FAILED");
    }}
    static string CopyOwnBrowserAddress(IntPtr window){
        string address="";
        var reader=new Thread(()=>{
            try{System.Windows.Forms.Clipboard.Clear();
                SetForegroundWindow(window);Thread.Sleep(150);
                Key(0x11,false);Press(0x4c);Key(0x11,true);Thread.Sleep(150);
                Key(0x11,false);Press(0x43);Key(0x11,true);Thread.Sleep(200);
                if(System.Windows.Forms.Clipboard.ContainsText())address=System.Windows.Forms.Clipboard.GetText();
            }finally{try{System.Windows.Forms.Clipboard.Clear();}catch{}}
        });reader.SetApartmentState(ApartmentState.STA);reader.Start();reader.Join(3000);return address;
    }
    static AutomationElement Window(){App.Refresh();Require(App.MainWindowHandle!=IntPtr.Zero,"NO_APP_WINDOW");return AutomationElement.FromHandle(App.MainWindowHandle);}
    static List<AutomationElement> Elements(AutomationElement window){return window.FindAll(TreeScope.Descendants,Condition.TrueCondition).Cast<AutomationElement>().ToList();}
    static string Name(AutomationElement e){try{return e.Current.IsPassword?"":e.Current.Name??"";}catch{return "";}}
    static string Text(AutomationElement w){return String.Join("\n",Elements(w).Select(Name));}
    static List<AutomationElement> Buttons(string label){
        return Elements(Window()).Where(e=>{
            try{return e.Current.ControlType==ControlType.Button&&Name(e)==label&&e.Current.IsEnabled&&!e.Current.IsOffscreen;}
            catch(ElementNotAvailableException){return false;}
        }).ToList();
    }
    static List<AutomationElement> AccountButtons(){return Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&e.Current.IsEnabled&&!e.Current.IsOffscreen&&Sha(Bytes(Challenge+"\0"+Name(e)))==AccountUiHash).ToList();}
    static bool ActiveToolApproval(){return Elements(Window()).Any(e=>!e.Current.IsOffscreen&&e.Current.IsEnabled&&e.Current.ControlType==ControlType.Button&&Name(e).EndsWith("允许一次",StringComparison.Ordinal));}
    static void AccountButton(){var matches=AccountButtons();Require(matches.Count==1,"ACCOUNT_BUTTON_NOT_UNIQUE");FocusPress(matches[0]);}
    static void FocusPress(AutomationElement e){
        for(int i=0;i<5;i++){
            ShowWindow(App.MainWindowHandle,5);SetForegroundWindow(App.MainWindowHandle);
            e.SetFocus();Thread.Sleep(200);
            if(e.Current.HasKeyboardFocus){Press(0x20);Thread.Sleep(350);return;}
        }
        // Covered capsules may reject direct focus while WebView's keyboard
        // navigation can still reach them. Never invoke a binding/DOM handler.
        for(int i=0;i<60;i++){
            Press(0x09);Thread.Sleep(50);
            var focused=AutomationElement.FocusedElement;
            if(focused!=null&&focused.GetRuntimeId().SequenceEqual(e.GetRuntimeId())){
                Press(0x20);Thread.Sleep(350);return;
            }
        }
        Click(e,App.MainWindowHandle);
    }
    static void Click(AutomationElement e,IntPtr window){
        ShowWindow(window,5);uint pid;uint foregroundThread=GetWindowThreadProcessId(GetForegroundWindow(),out pid);uint current=GetCurrentThreadId();
        bool attached=foregroundThread!=0&&foregroundThread!=current&&AttachThreadInput(current,foregroundThread,true);
        try{SetForegroundWindow(window);}finally{if(attached)AttachThreadInput(current,foregroundThread,false);}
        Thread.Sleep(200);Require(GetForegroundWindow()==window,"TARGET_FOREGROUND_REFUSED");var r=e.Current.BoundingRectangle;
        Require(!r.IsEmpty&&r.Width>0&&r.Height>0,"ELEMENT_NO_BOUNDS");
        var hit=AutomationElement.FromPoint(new System.Windows.Point(r.Left+r.Width/2,r.Top+r.Height/2));
        bool target=false;
        for(int depth=0;depth<6&&hit!=null;depth++,hit=TreeWalker.ControlViewWalker.GetParent(hit)){
            if(hit.GetRuntimeId().SequenceEqual(e.GetRuntimeId())){target=true;break;}
        }
        Require(target,"POINTER_HIT_TEST_MISMATCH");
        SetCursorPos((int)(r.Left+r.Width/2),(int)(r.Top+r.Height/2));
        mouse_event(2,0,0,0,UIntPtr.Zero);mouse_event(4,0,0,0,UIntPtr.Zero);Thread.Sleep(350);
    }
    static void Button(string label){
        // Reacquire an element replaced during first-run rendering. Never retry
        // after sending the key: a stale completion is not authority to click twice.
        for(int attempt=0;attempt<5;attempt++){
            try{
                var b=Buttons(label);Require(b.Count==1,"BUTTON_NOT_UNIQUE");
                ShowWindow(App.MainWindowHandle,5);uint pid;uint previous=GetWindowThreadProcessId(GetForegroundWindow(),out pid);uint current=GetCurrentThreadId();
                bool attached=previous!=0&&previous!=current&&AttachThreadInput(current,previous,true);
                try{SetForegroundWindow(App.MainWindowHandle);}finally{if(attached)AttachThreadInput(current,previous,false);}
                // Pointer activation does not depend on WebView exposing
                // HasKeyboardFocus for a HTML button. Bounds and foreground
                // are checked before sending one real mouse click.
                Click(b[0],App.MainWindowHandle);return;
            }catch(ElementNotAvailableException){Thread.Sleep(200);continue;}
        }
        throw new Exception("BUTTON_ELEMENT_STALE");
    }
    static bool Until(Func<bool> predicate,int seconds){var until=DateTime.UtcNow.AddSeconds(seconds);while(DateTime.UtcNow<until){Bound();try{if(predicate())return true;}catch(ElementNotAvailableException){}Thread.Sleep(700);}return false;}

    static RSA LoadPublic(string encoded){
        var p=Obj(Encoding.UTF8.GetString(Convert.FromBase64String(encoded)));
        Require(p.Count==2,"PUBLIC_KEY_FIELDS");var n=Convert.FromBase64String(S(p,"n"));var e=Convert.FromBase64String(S(p,"e"));
        Require(n.Length>=384&&n.Length<=512&&B64(e)=="AQAB","PUBLIC_KEY_SIZE");
        var rsa=new RSACng();rsa.ImportParameters(new RSAParameters{Modulus=n,Exponent=e});return rsa;
    }
    static object Encrypt(string code,string url,Dictionary<string,object> context){
        return EncryptValue(new {user_code=code,verify_url=url,challenge=Challenge,context=context},context);
    }
    static object EncryptValue(object value,Dictionary<string,object> context){
        var material=new byte[64];var iv=new byte[16];using(var rng=RandomNumberGenerator.Create()){rng.GetBytes(material);rng.GetBytes(iv);}
        var plain=Bytes(Json.Serialize(value));
        byte[] cipher;
        using(var aes=Aes.Create()){aes.Key=material.Take(32).ToArray();aes.IV=iv;aes.Mode=CipherMode.CBC;aes.Padding=PaddingMode.PKCS7;using(var t=aes.CreateEncryptor())cipher=t.TransformFinalBlock(plain,0,plain.Length);}
        var c=B64(Bytes(Json.Serialize(context)));var i=B64(iv);var ct=B64(cipher);byte[] mac;
        using(var h=new HMACSHA256(material.Skip(32).ToArray()))mac=h.ComputeHash(Bytes(c+"."+i+"."+ct));
        return new {context=c,iv=i,ciphertext=ct,wrapped=B64(PublicKey.Encrypt(material,RSAEncryptionPadding.OaepSHA256)),mac=B64(mac)};
    }
    static void ExportSyntheticBody(){
        if(BrowserProbe==null||!BrowserProbe.SyntheticOnly||BrowserProbe.SyntheticCapturedBody==null||String.IsNullOrWhiteSpace(S(C,"publicKey")))return;
        var file=Path.Combine(Root,"handoff","synthetic-body.json");if(File.Exists(file))return;
        var old=PublicKey;PublicKey=LoadPublic(S(C,"publicKey"));
        try{
            var ctx=new Dictionary<string,object>{{"repo",Repo},{"run_id",Run},{"attempt",Attempt},{"version",Version},{"stage","synthetic-body"},{"expires",Epoch()+600}};
            var bodies=BrowserProbe.Exchange.Bodies.Select(b=>B64(b)).ToArray();
            Save(file,Encrypt("SYNTHETIC",B64(Bytes(Json.Serialize(new {format="exact-bodies-base64-v1",bodies=bodies}))),ctx));
            Receipt["syntheticBodyEncryptedExport"]=true;
        }finally{PublicKey=old;}
    }
    static byte[] Get(string url){
        Require(url.StartsWith("https://api.github.com/repos/"+Repo+"/",StringComparison.Ordinal),"API_ORIGIN");
        var q=(HttpWebRequest)WebRequest.Create(url);q.UserAgent="Orca-Official-QA";q.Timeout=10000;q.ReadWriteTimeout=10000;
        q.Headers["Authorization"]="Bearer "+S(C,"githubToken");q.Accept="application/vnd.github+json";
        // Artifact downloads redirect to storage. Never forward the GitHub token there.
        q.AllowAutoRedirect=false;
        using(var r=(HttpWebResponse)q.GetResponse()){
          if((int)r.StatusCode==302){
            var uri=new Uri(r.Headers["Location"]);Require(uri.Scheme=="https"&&uri.UserInfo=="","ARTIFACT_REDIRECT");
            var download=(HttpWebRequest)WebRequest.Create(uri);download.AllowAutoRedirect=false;download.Timeout=10000;
            using(var response=download.GetResponse())using(var body=response.GetResponseStream())return ReadBound(body);
          }
          using(var s=r.GetResponseStream())return ReadBound(s);
        }
    }
    static byte[] ReadBound(Stream s){using(var b=new MemoryStream()){
            var buf=new byte[8192];int n;while((n=s.Read(buf,0,buf.Length))>0){b.Write(buf,0,n);Require(b.Length<=1048576,"API_RESPONSE_LIMIT");}return b.ToArray();
        }}
    static Dictionary<string,object> Control(string kind){
        var listing=Obj(Encoding.UTF8.GetString(Get("https://api.github.com/repos/"+Repo+"/actions/artifacts?per_page=100")));
        foreach(var a in (System.Collections.IEnumerable)listing["artifacts"]){
            var artifact=(Dictionary<string,object>)a;var name=S(artifact,"name");
            if(!name.StartsWith("qa-control-"+Run+"-"+kind+"-",StringComparison.Ordinal)||Convert.ToBoolean(artifact["expired"]))continue;
            var id=S(artifact,"id");if(UsedSignals.Contains(id))continue;UsedSignals.Add(id);
            var zip=Get("https://api.github.com/repos/"+Repo+"/actions/artifacts/"+id+"/zip");
            using(var z=new ZipArchive(new MemoryStream(zip))){
                if(z.Entries.Count!=1||z.Entries[0].FullName!="signal.json"||z.Entries[0].Length>131072)continue;
                string raw;using(var reader=new StreamReader(z.Entries[0].Open()))raw=reader.ReadToEnd();
                var env=Obj(raw);var payload=Convert.FromBase64String(S(env,"payload"));var sig=Convert.FromBase64String(S(env,"signature"));
                if(!PublicKey.VerifyData(payload,sig,HashAlgorithmName.SHA256,RSASignaturePadding.Pss))continue;
                var value=Obj(Encoding.UTF8.GetString(payload));
                if(S(value,"repo")!=Repo||S(value,"run_id")!=Run||S(value,"attempt")!=Attempt||S(value,"version")!=Version||S(value,"challenge")!=Challenge||S(value,"kind")!=kind)continue;
                long expiry=Convert.ToInt64(value["expires"]);if(expiry<Epoch()||expiry>Epoch()+300)continue;
                return value;
            }
        }return null;
    }
    static Dictionary<string,object> WaitControl(string kind,int seconds){
        var deadline=DateTime.UtcNow.AddSeconds(seconds);while(DateTime.UtcNow<deadline){Bound();
            try{if(kind!="stop"&&Control("stop")!=null)throw new Exception("HOST_STOP");var v=Control(kind);if(v!=null)return v;}
            catch(WebException){Event("CONTROL_FETCH_RETRY");}
            Thread.Sleep(3000);
        }throw new Exception("CONTROL_TIMEOUT");
    }
    static void Launch(bool preserveProfile=false){
        var env=new SortedDictionary<string,string>(StringComparer.OrdinalIgnoreCase);
        foreach(var k in new[]{"SystemRoot","WINDIR","SystemDrive","ProgramFiles","ProgramFiles(x86)","ProgramW6432","OS","PROCESSOR_ARCHITECTURE","NUMBER_OF_PROCESSORS"}){var v=Environment.GetEnvironmentVariable(k);if(v!=null)env[k]=v;}
        foreach(var k in new[]{"APPDATA","LOCALAPPDATA","HOME","USERPROFILE","TEMP","TMP","WEBVIEW2_USER_DATA_FOLDER"}){var p=Path.Combine(Root,"profile",k);Directory.CreateDirectory(p);env[k]=p;}
        env["PATH"]=Environment.GetEnvironmentVariable("WINDIR")+"\\System32";
        env["WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"]="--force-renderer-accessibility";
        string proxyConfig="";
        if(BrowserProbe!=null){var proxy="http://127.0.0.1:"+BrowserProbe.ProxyPort;env["HTTPS_PROXY"]=proxy;env["HTTP_PROXY"]=proxy;env["NO_PROXY"]="";
            proxyConfig="\n[network]\nproxy_mode = \"custom\"\nproxy_url = \""+proxy+"\"\n";}
        var cfg=Path.Combine(env["APPDATA"],"orca");Directory.CreateDirectory(cfg);
        if(!preserveProfile){
        Require(!File.Exists(Path.Combine(cfg,"config.toml")),"FRESH_PROFILE_REQUIRED");
        File.WriteAllText(Path.Combine(cfg,"config.toml"),"language = \"zh\"\n[desktop]\nlanguage = \"zh\"\nui_style = \"modern\"\nclose_behavior = \"quit\"\ncheck_updates = false\nassistant_auto_memory_enabled = false\nassistant_memory_recall_enabled = false\n[permissions]\nmode = \"ask\"\nask = [\"read_file\"]\ndeny = [\"bash\", \"write_file\", \"edit_file\", \"multi_edit\", \"web_fetch\", \"web_search\", \"task\", \"run_skill\"]\n",new UTF8Encoding(false));
        File.AppendAllText(Path.Combine(cfg,"config.toml"),proxyConfig,new UTF8Encoding(false));
        }else Require(File.Exists(Path.Combine(cfg,"config.toml")),"RESTART_PROFILE_MISSING");
        var block=String.Join("\0",env.Select(p=>p.Key+"="+p.Value))+"\0\0";var ptr=Marshal.StringToHGlobalUni(block);
        var si=new STARTUPINFO{cb=Marshal.SizeOf(typeof(STARTUPINFO))};PI pi;
        Job=CreateJobObject(IntPtr.Zero,null);var limits=new EXTENDED();limits.basic.flags=0x2000;
        Require(Job!=IntPtr.Zero&&SetInformationJobObject(Job,9,ref limits,Marshal.SizeOf(typeof(EXTENDED))),"JOB_SETUP");
        var exe=Path.Combine(Root,"app","Orca.exe");
        Require(CreateProcess(exe,new StringBuilder("\""+exe+"\""),IntPtr.Zero,IntPtr.Zero,false,0x404,ptr,Path.Combine(Root,"workspace"),ref si,out pi),"APP_CREATE");
        Marshal.FreeHGlobal(ptr);
        if(!AssignProcessToJobObject(Job,pi.process)){TerminateProcess(pi.process,90);throw new Exception("APP_JOB_ASSIGN");}
        Require(ResumeThread(pi.thread)!=0xffffffff,"APP_RESUME");CloseHandle(pi.thread);CloseHandle(pi.process);
        App=Process.GetProcessById(pi.pid);
    }
    static void Preflight(){
        Require(Environment.UserInteractive&&Process.GetCurrentProcess().SessionId!=0,"NO_INTERACTIVE_SESSION");
        var input=OpenInputDesktop(0,false,0x100);Require(input!=IntPtr.Zero,"NO_INPUT_DESKTOP");CloseDesktop(input);
        Require(Process.GetProcessesByName("Orca").Length==0,"EXISTING_ORCA");
        foreach(var p in Process.GetProcessesByName("msedge"))InitialEdges.Add(p.Id);
        Require(InitialEdges.Count==0,"EXISTING_EDGE");
        // Pump the window on its own STA thread. Input stays real SendInput;
        // no text setter or synthetic control event can make this test pass.
        System.Windows.Forms.Form form=null;System.Windows.Forms.TextBox box=null;
        var ready=new ManualResetEvent(false);
        var ui=new Thread(()=>{
            form=new System.Windows.Forms.Form();box=new System.Windows.Forms.TextBox();
            form.Text="ORCA_QA_INTERACTIVE_PROBE";form.Width=360;form.Height=180;form.TopMost=true;
            form.StartPosition=System.Windows.Forms.FormStartPosition.CenterScreen;
            box.Left=30;box.Top=30;box.Width=260;form.Controls.Add(box);
            form.Shown+=(sender,args)=>ready.Set();
            System.Windows.Forms.Application.Run(form);form.Dispose();
        });
        ui.SetApartmentState(ApartmentState.STA);ui.IsBackground=true;ui.Start();
        Require(ready.WaitOne(10000),"PROBE_WINDOW_TIMEOUT");
        bool foreground=false,focused=false,typed=false;Point point=Point.Empty;IntPtr handle=IntPtr.Zero;
        try{
            form.Invoke((Action)(()=>{handle=form.Handle;point=box.PointToScreen(new Point(20,10));}));
            form.Invoke((Action)(()=>{ShowWindow(form.Handle,5);form.Activate();}));
            SetForegroundWindow(handle);Thread.Sleep(300);SetCursorPos(point.X,point.Y);
            mouse_event(2,0,0,0,UIntPtr.Zero);mouse_event(4,0,0,0,UIntPtr.Zero);Thread.Sleep(300);
            foreground=GetForegroundWindow()==handle;
            form.Invoke((Action)(()=>focused=box.Focused));
            for(int attempt=0;attempt<3&&!typed;attempt++){
                form.Invoke((Action)(()=>{form.Activate();box.Focus();}));SetForegroundWindow(handle);Thread.Sleep(400);
                foreground=GetForegroundWindow()==handle;form.Invoke((Action)(()=>focused=box.Focused));
                if(foreground&&focused){Key(0x11,false);Press(0x41);Key(0x11,true);Type("QA\u4e2d\u6587");Thread.Sleep(600);form.Invoke((Action)(()=>typed=box.Text=="QA\u4e2d\u6587"));}
            }
            Save(Path.Combine(Pub,"preflight.json"),new {interactive=true,session=Process.GetCurrentProcess().SessionId,
                visibleWindow=true,foreground=foreground,textboxFocused=focused,unicodeInput=typed,passwordsPresent=false});
            Require(typed,"VISIBLE_INPUT_PROBE_FAILED");
            using(var image=new Bitmap(160,80))using(var g=Graphics.FromImage(image)){
                g.CopyFromScreen(point.X-20,point.Y-10,0,0,image.Size);
                var colors=new HashSet<int>();for(int x=0;x<160;x+=8)for(int y=0;y<80;y+=8)colors.Add(image.GetPixel(x,y).ToArgb());
                Require(colors.Count>1,"BLANK_SCREEN_PROBE");
            }
        }finally{form.BeginInvoke((Action)(()=>form.Close()));ui.Join(3000);ready.Dispose();}
        Save(Path.Combine(Pub,"preflight.json"),new {interactive=true,session=Process.GetCurrentProcess().SessionId,visibleWindow=true,mouseAndUnicodeInput=true,screenNonblank=true,passwordsPresent=false});
    }
    static string VerifyBrowser(){
        using(var key=Registry.CurrentUser.OpenSubKey(@"Software\Microsoft\Windows\Shell\Associations\UrlAssociations\https\UserChoice")){
            Require(key!=null&&Convert.ToString(key.GetValue("ProgId"))=="MSEdgeHTM","DEFAULT_NOT_EDGE");
        }
        if(BrowserProbe!=null){
            string observed=null;
            Require(Until(()=>{try{observed=BrowserProbe.Pages().FirstOrDefault(OwnedBrowser.ExactDesktop);return observed!=null&&BrowserProbe.LoginTunnels>0;}catch(WebException){return false;}},45),"CDP_EXACT_LOGIN_PAGE_NOT_OBSERVED");
            Receipt["defaultBrowserObserved"]=true;Receipt["browserOrigin"]="https://login.aichat.diy/desktop";
            Receipt["urlObservation"]="loopback CDP page URL projected in memory; query not exported";
            Receipt["browserLaunch"]="neutral clean-runner Edge prelaunch; official OS URL action reused process";
            return observed;
        }
        int visibleEdges=0;bool sawAddress=false,sawExpectedHost=false,sawHttps=false,sawFirstRun=false;
        string result=null;bool found=Until(()=>{
            var ownedEdges=new List<object>();
            foreach(var edge in Process.GetProcessesByName("msedge"))if(!InitialEdges.Contains(edge.Id)){
                try{ownedEdges.Add(new{pid=edge.Id,exe=edge.MainModule.FileName,startTicks=edge.StartTime.ToUniversalTime().Ticks});}catch{}
            }
            Save(Path.Combine(Root,"private","edge-processes.json"),ownedEdges);
            foreach(var p in Process.GetProcessesByName("msedge")){
                if(InitialEdges.Contains(p.Id)||p.SessionId!=Process.GetCurrentProcess().SessionId||p.MainWindowHandle==IntPtr.Zero)continue;
                visibleEdges++;
                var w=AutomationElement.FromHandle(p.MainWindowHandle);
                var edits=Elements(w).Where(e=>e.Current.ControlType==ControlType.Edit&&!e.Current.IsPassword);
                foreach(var e in edits){object value;if(!e.TryGetCurrentPattern(ValuePattern.Pattern,out value))continue;
                    sawAddress=true;var s=((ValuePattern)value).Current.Value;Uri u;
                    if(s.StartsWith("login.aichat.diy/",StringComparison.Ordinal)){sawExpectedHost=true;
                        SetForegroundWindow(p.MainWindowHandle);Key(0x12,false);Press(0x44);Key(0x12,true);Thread.Sleep(100);
                        s=((ValuePattern)value).Current.Value;
                    }
                    if(s.StartsWith("https://",StringComparison.Ordinal))sawHttps=true;
                    if(s.Contains("login.aichat.diy"))sawExpectedHost=true;
                    if(Uri.TryCreate(s,UriKind.Absolute,out u)&&u.Scheme=="https"&&u.Host=="login.aichat.diy"&&u.AbsolutePath=="/desktop"&&u.Query.StartsWith("?code=")){
                        var code=Uri.UnescapeDataString(u.Query.Substring(6));
                        if(Regex.IsMatch(code,"^[A-Z2-9]{4}-[A-Z2-9]{4}$"))result=s;
                    }
                }
                if(result==null){
                    var copied=CopyOwnBrowserAddress(p.MainWindowHandle);Uri u;
                    if(Uri.TryCreate(copied,UriKind.Absolute,out u)&&u.Scheme=="https"&&u.Host=="login.aichat.diy"&&u.AbsolutePath=="/desktop"&&u.Query.StartsWith("?code=")){
                        var code=Uri.UnescapeDataString(u.Query.Substring(6));
                        if(Regex.IsMatch(code,"^[A-Z2-9]{4}-[A-Z2-9]{4}$")){result=copied;sawAddress=true;sawHttps=true;sawExpectedHost=true;}
                    }
                }
                var names=Text(w);Require(!names.Contains("ERR_CERT_")&&!names.Contains("你的连接不是专用连接")&&!names.Contains("Your connection isn't private"),"TLS_WARNING");
                sawFirstRun|=names.Contains("Welcome to Microsoft Edge")||names.Contains("欢迎使用 Microsoft Edge")||names.Contains("Sign in to sync");
                if(result!=null){Require(names.Contains("登录")||names.Contains("授权")||p.MainWindowTitle.Contains("登录"),"LOGIN_PAGE_CONTENT_MISSING");return true;}
            }return false;
        },45);
        Receipt["browserDiagnostic"]=new {edgeWindowObserved=visibleEdges>0,addressFieldObserved=sawAddress,expectedHostObserved=sawExpectedHost,
            explicitHttpsObserved=sawHttps,firstRunObserved=sawFirstRun,appWaiting=Text(Window()).Contains("等待授权"),
            appNetworkError=Text(Window()).Contains("登录网络不可用"),loginResponseError=Text(Window()).Contains("登录服务响应异常")};
        Require(found,"DEFAULT_EDGE_NOT_OBSERVED");
        var edges=new List<object>();foreach(var p in Process.GetProcessesByName("msedge"))if(!InitialEdges.Contains(p.Id)){
            try{edges.Add(new{pid=p.Id,exe=p.MainModule.FileName,startTicks=p.StartTime.ToUniversalTime().Ticks});}catch{}
        }
        Save(Path.Combine(Root,"private","edge-processes.json"),edges);
        Receipt["defaultBrowserObserved"]=true;Receipt["browserOrigin"]="https://login.aichat.diy/desktop";
        Receipt["browserLaunch"]="official UI click; no explicit browser launch";
        return result;
    }
    static void SignOut(){
        if(!LoggedIn)return;
        Enter("SIGNOUT_ACCOUNT_MENU");
        if(Buttons("仅退出此设备").Count==0)AccountButton();
        Require(Until(()=>Buttons("仅退出此设备").Count==1,10),"SIGNOUT_MENU");Button("仅退出此设备");
        Enter("SIGNOUT_CONFIRMATION");
        Require(Until(()=>Text(Window()).Contains("确认仅退出此设备？"),10),"SIGNOUT_CONFIRM");
        var b=Buttons("仅退出此设备");Require(b.Count==2,"SIGNOUT_BUTTON");
        FocusPress(b.OrderBy(e=>e.Current.BoundingRectangle.Top).Last());
        Require(Until(()=>Buttons("登录").Count==1&&AccountButtons().Count==0,20),"SIGNOUT_NOT_OBSERVED");
        LoggedOut=true;Receipt["authenticatedLogout"]=true;Event("SIGNED_OUT_UI");
    }
    static void RunSyntheticExchange(){
        var exchange=new SyntheticExchange(Hex(12),Hex(16),137);
        exchange.ToolPath=Path.Combine(Root,"workspace",exchange.FileName);
        if(BrowserProbe.Broker!=null)exchange.Prompt="["+exchange.Marker+"] 只调用一次 read_file 读取 "+exchange.ToolPath+"。禁止其他工具、网络和写文件。最终只输出 JSON：ticket 与 quantity，quantity 为整数。不要解释。";
        BrowserProbe.Exchange=exchange;
        if(BrowserProbe.Broker!=null){BrowserProbe.Broker.Prompt=exchange.Prompt;BrowserProbe.Broker.TicketNonce=exchange.Nonce;BrowserProbe.Broker.Quantity=exchange.Quantity;BrowserProbe.Broker.ExpectedPath=exchange.ToolPath;}
        Require(Text(Window()).Contains("需要批准"),"SYNTHETIC_APPROVAL_MODE");
        File.WriteAllText(exchange.ToolPath,"票据："+exchange.Nonce+"\n数量："+exchange.Quantity+"\n",new UTF8Encoding(false));
        var editors=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("给 O.R.C.A.")).ToList();
        Require(editors.Count==1,"CAPTURE_COMPOSER_MISSING");
        Click(editors[0],App.MainWindowHandle);Type(exchange.Prompt);Press(0x0d);
        Event("SYNTHETIC_MARKED_USER_SENT");
        Require(Until(()=>ActiveToolApproval()||BrowserProbe.Broker!=null&&BrowserProbe.Broker.Failure!=null,BrowserProbe.Broker!=null?480:40),"SYNTHETIC_NO_TOOL_APPROVAL");
        if(BrowserProbe.Broker!=null)Require(BrowserProbe.Broker.Failure==null,BrowserProbe.Broker.Failure??"BROKER_UNKNOWN_FAILURE");
        if(Buttons("详情").Count==1)Button("详情");
        string scope=null;
        foreach(var label in Elements(Window()).Where(e=>Name(e)=="read_file")){
            var parent=label;
            for(int i=0;i<6&&parent!=null;i++,parent=TreeWalker.ControlViewWalker.GetParent(parent)){
                string text=Text(parent);
                if(text.Contains("允许一次")&&!text.Contains("给 O.R.C.A.")){scope=text;break;}
            }
            if(scope!=null)break;
        }
        Require(scope!=null&&!Regex.IsMatch(scope,@"(?:\.\.[\\/]|powershell|cmd\.exe|https?://|bash|write_file|edit_file)",RegexOptions.IgnoreCase),"SYNTHETIC_UNSAFE_TOOL");
        string full=Path.Combine(Root,"workspace",exchange.FileName);
        Require(scope.Split('\n').Any(s=>s.Trim()==exchange.FileName||String.Equals(s.Trim(),full,StringComparison.OrdinalIgnoreCase)),"SYNTHETIC_PATH_NOT_EXACT");
        var allowed=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&!e.Current.IsOffscreen&&e.Current.IsEnabled&&Name(e).EndsWith("允许一次")).ToList();
        Require(allowed.Count==1,"SYNTHETIC_ALLOW_NOT_UNIQUE");
        Click(allowed[0],App.MainWindowHandle);Event("SYNTHETIC_READ_FILE_ALLOWED");
        Require(Until(()=>exchange.ToolReturnVerified||BrowserProbe.Broker!=null&&(BrowserProbe.Broker.ToolReturn||BrowserProbe.Broker.Failure!=null)||BrowserProbe.SyntheticFailure!=null,BrowserProbe.Broker!=null?480:40),"SYNTHETIC_REAL_TOOL_RETURN_MISSING");
        if(BrowserProbe.Broker!=null)Require(BrowserProbe.Broker.Failure==null,BrowserProbe.Broker.Failure??"BROKER_UNKNOWN_FAILURE");
        Require(BrowserProbe.SyntheticFailure==null,BrowserProbe.SyntheticFailure??"SYNTHETIC_UNKNOWN_FAILURE");
        Require(Until(()=>{
            if(ActiveToolApproval())return false;
            foreach(Match m in Regex.Matches(Text(Window()),@"\{[^{}]{0,1000}\}"))try{
                var p=Obj(m.Value);if(p.Count==2&&S(p,"ticket")==exchange.Nonce&&Convert.ToInt32(p["quantity"])==exchange.Quantity)return true;
            }catch{}
            return false;
        },30),"SYNTHETIC_FINAL_NOT_OBSERVED");
        Receipt["syntheticFormalRequests"]=exchange.Bodies.Select(raw=>{
            var p=Obj(Encoding.UTF8.GetString(raw));var messages=((System.Collections.IEnumerable)p["messages"]).Cast<Dictionary<string,object>>().ToList();
            return new {sha256=Sha(raw),bytes=raw.Length,messageCount=messages.Count,toolCount=((System.Collections.IEnumerable)p["tools"]).Cast<object>().Count(),
                systemBytes=messages.Where(x=>S(x,"role")=="system").Sum(x=>Bytes(S(x,"content")).Length),modelExecuted=false,notTokenCount=true};
        }).ToArray();
        Receipt["actualUserMarkerMatched"]=true;Receipt["syntheticToolReturnVerified"]=true;
        Receipt["syntheticFinalCorrect"]=true;Receipt["syntheticApprovedCalls"]=1;
        Receipt["auxiliaryRequestsDenied"]=exchange.AuxiliaryDenied;
        Event("SYNTHETIC_EXCHANGE_VERIFIED");
    }
    static void SetupBroker(bool offline){
        BrowserProbe.Broker=new BrokerGate{Offline=offline,Context=new Dictionary<string,object>{{"repo",Repo},{"run_id",Run},{"attempt",Attempt},{"version",Version},{"challenge",Challenge}},
            Encrypt=EncryptValue,Publish=(name,value)=>Save(Path.Combine(Root,"handoff","broker-"+name+".json"),value),
            Wait=(kind,seconds)=>{var control=WaitControl(kind,seconds);return (Dictionary<string,object>)control["encrypted"];}};
    }
    static void AddLegacyEmptyKey(){
        Enter("LEGACY_EMPTY_KEY_UI");
        var composer=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("给 O.R.C.A.")).ToList();
        Require(composer.Count==1,"LEGACY_COMPOSER_MISSING");Click(composer[0],App.MainWindowHandle);
        SetForegroundWindow(App.MainWindowHandle);Key(0x11,false);Press(0x4b);Key(0x11,true);
        Require(Until(()=>Elements(Window()).Any(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("搜索会话")),8),"LEGACY_PALETTE_NOT_OPEN");
        var search=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("搜索会话")).ToList();
        Require(search.Count==1,"LEGACY_SEARCH_NOT_UNIQUE");Click(search[0],App.MainWindowHandle);
        Type("设置");Thread.Sleep(500);
        object pattern;Require(search[0].TryGetCurrentPattern(ValuePattern.Pattern,out pattern)&&((ValuePattern)pattern).Current.Value=="设置","LEGACY_QUERY_NOT_TYPED");
        Press(0x0d);
        Require(Until(()=>Elements(Window()).Any(e=>e.Current.ControlType==ControlType.Button&&Name(e).StartsWith("模型",StringComparison.Ordinal)),10),"LEGACY_SETTINGS_NOT_OPEN");
        var modelTabs=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&!e.Current.IsOffscreen&&Name(e).StartsWith("模型",StringComparison.Ordinal)).ToList();
        Require(modelTabs.Count==1,"LEGACY_MODEL_TAB_NOT_UNIQUE");Click(modelTabs[0],App.MainWindowHandle);
        Require(Until(()=>Buttons("接入").Count==1,8),"LEGACY_ACCESS_TAB_MISSING");Button("接入");
        Require(Until(()=>Buttons("+ 添加模型服务").Count==1,10),"LEGACY_ADD_PROVIDER_MISSING");
        Button("+ 添加模型服务");
        Require(Until(()=>Elements(Window()).Any(e=>e.Current.ControlType==ControlType.TabItem&&Name(e)=="官方供应商")||Buttons("官方供应商").Count==1,10),"LEGACY_OFFICIAL_TAB_MISSING");
        var official=Elements(Window()).Where(e=>(e.Current.ControlType==ControlType.Button||e.Current.ControlType==ControlType.TabItem)&&Name(e)=="官方供应商"&&!e.Current.IsOffscreen).ToList();
        Require(official.Count==1,"LEGACY_OFFICIAL_NOT_UNIQUE");Click(official[0],App.MainWindowHandle);
        Require(Until(()=>Elements(Window()).Any(e=>Name(e).Contains("DeepSeek 官方")),10),"LEGACY_DEEPSEEK_MISSING");
        var deep=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&Name(e).StartsWith("DeepSeek 官方")).ToList();
        Require(deep.Count==1,"LEGACY_DEEPSEEK_NOT_UNIQUE");Click(deep[0],App.MainWindowHandle);
        // Newly constructed form; never type, read, export, or prefill a key.
        var add=Elements(Window()).FirstOrDefault(e=>e.Current.ControlType==ControlType.Button&&Name(e)=="添加供应商");
        if(add!=null&&add.Current.IsOffscreen){object scroll;if(add.TryGetCurrentPattern(ScrollItemPattern.Pattern,out scroll))((ScrollItemPattern)scroll).ScrollIntoView();Thread.Sleep(300);}
        Require(Buttons("添加供应商").Count==1,"LEGACY_EMPTY_KEY_ADD_DISABLED");
        Enter("LEGACY_CONFIRM_EMPTY_KEY");FocusPress(Buttons("添加供应商")[0]);
        Require(Until(()=>Buttons("添加供应商").Count==0,10),"LEGACY_ADD_NOT_COMPLETED");
        Receipt["legacyEmptyKeyUiAdded"]=true;
        Enter("LEGACY_EMPTY_KEY_ADDED");
        Press(0x1b);Thread.Sleep(400);
    }
    static void Agent(){
        var go=WaitControl("go",240);Require(S(go,"account_ui_hash")==AccountUiHash&&S(go,"model")=="local-slot-main","GO_ACCOUNT_MODEL");
        long generation=Convert.ToInt64(go["generation"]),budget=Convert.ToInt64(go["max_micros"]);
        Require(generation>0&&budget>0&&budget<=10000,"GO_BUDGET");
        string label=S(go,"model_label");Require(label.Length>0&&label.Length<180,"GO_MODEL_LABEL");
        Require(S(go,"model_id")=="lens-main"&&Convert.ToInt32(go["max_requests"])<=3&&Convert.ToInt32(go["max_output_tokens"])<=128,"GO_SCOPE");
        long notAfter=Convert.ToInt64(go["not_after"]);Require(notAfter>Epoch()&&notAfter<=Epoch()+1200,"GO_WINDOW_EXPIRED");
        var guard=new TrialGuard{Generation=generation,Label=label,NotAfter=notAfter,MaxMicros=budget,MaxRequests=Convert.ToInt32(go["max_requests"]),MaxOutput=Convert.ToInt32(go["max_output_tokens"]),Context=Convert.ToInt32(go["context_length"]),
            InputRate=Decimal.Parse(S(go,"input_rate"),System.Globalization.CultureInfo.InvariantCulture),CacheRate=Decimal.Parse(S(go,"cache_rate"),System.Globalization.CultureInfo.InvariantCulture),OutputRate=Decimal.Parse(S(go,"output_rate"),System.Globalization.CultureInfo.InvariantCulture),Multiplier=Decimal.Parse(S(go,"multiplier"),System.Globalization.CultureInfo.InvariantCulture)};
        Require(BrowserProbe!=null,"AGENT_EGRESS_REQUIRED");BrowserProbe.Guard=guard;BrowserProbe.ExpectedModel="lens-main";BrowserProbe.AgentEnabled=true;
        var selected=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&Name(e)==label&&!e.Current.IsOffscreen).ToList();
        Require(selected.Count>=1,"SELECTED_MODEL_DIFFERS_FROM_HOST");
        var root=Window();Require(Text(root).Contains("需要批准"),"APPROVAL_MODE_REQUIRED");
        // The official process already starts in this isolated synthetic cwd.
        // Folder-picker acceptance is reported separately, not needed for reading it.
        Receipt["workspaceSource"]="isolated process working directory; picker not verified";
        string nonce=Hex(16);int qty=BitConverter.ToUInt16(Guid.NewGuid().ToByteArray(),0)%700+100;
        File.WriteAllText(Path.Combine(Root,"workspace","ticket.txt"),"票据："+nonce+"\n数量："+qty+"\n",new UTF8Encoding(false));
        var editors=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("给 O.R.C.A.")).ToList();
        Require(editors.Count==1,"COMPOSER_NOT_UNIQUE");SetForegroundWindow(App.MainWindowHandle);editors[0].SetFocus();Thread.Sleep(200);
        Type("只调用一次 read_file 读取当前工作区 ticket.txt。禁止其他工具、shell、网络或写文件。最终只输出 JSON：ticket 与 quantity，quantity 为整数。不重复读文件。不要解释。");
        Button("发送（Enter）");Sent=true;Event("ONE_SYNTHETIC_PROMPT_SENT");
        Require(Until(()=>Text(Window()).Contains("允许工具调用"),120),"NO_TOOL_APPROVAL");
        string approval=Text(Window());Require(approval.Contains("read_file")&&approval.Contains("ticket.txt"),"WRONG_TOOL");
        if(Buttons("详情").Count==1){Button("详情");approval=Text(Window());}
        var toolLabels=Elements(Window()).Where(e=>Name(e)=="read_file").ToList();
        Require(toolLabels.Count>=1,"NO_READ_FILE_LABEL");
        string scope=null;
        foreach(var toolLabel in toolLabels){
            var parent=toolLabel;
            for(int depth=0;depth<5&&parent!=null;depth++,parent=TreeWalker.ControlViewWalker.GetParent(parent)){
                string text=Text(parent);
                if(text.Contains("允许一次")&&!text.Contains("给 O.R.C.A.")){scope=text;break;}
            }
            if(scope!=null)break;
        }
        Require(scope!=null&&!Regex.IsMatch(scope,@"(?:\.\.[\\/]|powershell|cmd\.exe|https?://|bash|write_file|edit_file)",RegexOptions.IgnoreCase),"UNSAFE_TOOL_ARGUMENT");
        string expectedPath=Path.Combine(Root,"workspace","ticket.txt");
        Require(scope.Split('\n').Any(s=>s.Trim()=="ticket.txt"||String.Equals(s.Trim(),expectedPath,StringComparison.OrdinalIgnoreCase)),"TOOL_PATH_NOT_EXACT");
        var allowed=Buttons("允许一次");if(allowed.Count==0)allowed=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&Name(e).EndsWith("允许一次")).ToList();
        Require(allowed.Count==1,"TOOL_ALLOW_NOT_UNIQUE");FocusPress(allowed[0]);Event("READ_FILE_ALLOWED_ONCE");
        Require(Until(()=>!ActiveToolApproval(),8),"FIRST_TOOL_DIALOG_DID_NOT_DISMISS");
        bool correct=false;var deadline=DateTime.UtcNow.AddSeconds(180);bool executionObserved=false;
        var observation=new ToolObservation();observation.Observe(false,false,false,false);
        while(DateTime.UtcNow<deadline){Bound();string view=Text(Window());
            Require(!ActiveToolApproval(),"SECOND_TOOL_REFUSED");
            if(!executionObserved){
                var cards=Elements(Window()).Where(e=>!e.Current.IsOffscreen&&e.Current.ControlType==ControlType.Button&&Name(e).Contains("read_file")&&Name(e).Contains("ticket.txt")).ToList();
                if(cards.Count==1){
                    FocusPress(cards[0]);
                    var parent=TreeWalker.ControlViewWalker.GetParent(cards[0]);
                    for(int d=0;d<4&&parent!=null;d++,parent=TreeWalker.ControlViewWalker.GetParent(parent)){
                        string body=Text(parent);if(body.Contains("给 O.R.C.A."))break;
                        if(body.Contains("票据："+nonce)&&body.Contains("数量："+qty)){executionObserved=true;break;}
                    }
                }
            }
            var matches=Regex.Matches(view,@"\{[^{}]{0,1000}\}");
            foreach(Match m in matches)try{var parsed=Obj(m.Value);if(parsed.Count==2&&S(parsed,"ticket")==nonce&&Convert.ToInt32(parsed["quantity"])==qty)correct=true;}catch{}
            if(observation.Observe(false,correct,executionObserved,Buttons("发送（Enter）").Count==1)==ToolObservation.State.Complete)break;
            Thread.Sleep(1000);
        }
        Require(correct&&executionObserved,"FINAL_OR_TOOL_RECEIPT_MISSING");
        Receipt["agentFinalCorrect"]=true;Receipt["approvedReadFileCalls"]=1;Receipt["generationFromHostReceipt"]=generation;
        Receipt["budgetMicrosFromHost"]=budget;Event("FINAL_SYNTHETIC_PRODUCT_CORRECT");
        Save(Path.Combine(Pub,"product.json"),new {run_id=Run,attempt=Attempt,version=Version,correct=true,readFileReceiptObserved=true,
            approvedCalls=1,modelLabel=label,generationFromHost= generation,productSchema="ticket,quantity",rawContentExported=false});
        var settled=WaitControl("settled",120);var sr=(Dictionary<string,object>)settled["settlement"];
        Require(Convert.ToBoolean(sr["balanced"])&&Convert.ToInt64(sr["held"])==0&&Convert.ToInt64(sr["generation"])==generation&&Convert.ToInt64(sr["charged_micros"])<=budget,"SETTLEMENT_REFUSED");
        Receipt["settlement"]=sr;Event("HOST_SETTLEMENT_VERIFIED");
    }
    static int Main(string[] args){
        SetProcessDPIAware();
        if(args.Length==1&&args[0]=="--broker-gate-test")return BrokerGate.SelfTest();
        if(args.Length==1&&args[0]=="--synthetic-exchange-test")return SyntheticExchange.SelfTest();
        if(args.Length==1&&args[0]=="--tool-observation-test")return ToolObservation.SelfTest();
        if(args.Length==1&&args[0]=="--trial-guard-test")return TrialGuard.SelfTest();
        if(args.Length==1&&args[0]=="--url-policy-test"){
            if(!OwnedBrowser.ExactDesktop("https://login.aichat.diy/desktop?code=ABCD-EFGH"))return 6;
            foreach(var value in new[]{"http://login.aichat.diy/desktop?code=ABCD-EFGH","https://login.aichat.diy.evil/desktop?code=ABCD-EFGH","https://login.aichat.diy/admin?code=ABCD-EFGH","https://user@login.aichat.diy/desktop?code=ABCD-EFGH","https://login.aichat.diy/desktop?code=ABCD-EFGH&x=1","https://login.aichat.diy/desktop?code=ABCD-EFGH#x"})if(OwnedBrowser.ExactDesktop(value))return 7;
            if(!OwnedBrowser.Allowed("login.aichat.diy:443")||OwnedBrowser.Allowed("router.aichat.diy:443")||OwnedBrowser.Allowed("login.aichat.diy.evil:443"))return 8;
            if(!OwnedBrowser.CatalogAllowed("GET","/v1/models"))return 9;
            foreach(var path in new[]{"/v1/chat/completions","/v1/models?x=1","/v1/models/","https://router.aichat.diy/v1/models","/admin"})if(OwnedBrowser.CatalogAllowed("GET",path))return 10;
            if(OwnedBrowser.CatalogAllowed("POST","/v1/models"))return 11;
            return 0;
        }
        if(args.Length==3&&args[0]=="--crypto-test"){
            try{
                PublicKey=LoadPublic(File.ReadAllText(args[1]).Trim());Challenge=new String('a',64);
                var context=new Dictionary<string,object>{{"repo","test/repo"},{"run_id","123456"},{"attempt","1"},{"version","3.0.20"},{"stage","challenge"},{"expires",Epoch()+120}};
                Save(args[2],Encrypt("ABCD-EFGH","https://login.aichat.diy/desktop?code=ABCD-EFGH",context));
                return 0;
            }catch{return 3;}
        }
        if(args.Length==3&&args[0]=="--signature-test"){
            try{
                using(var rsa=LoadPublic(File.ReadAllText(args[1]).Trim())){
                    var envelope=Obj(File.ReadAllText(args[2]));
                    return rsa.VerifyData(Convert.FromBase64String(S(envelope,"payload")),Convert.FromBase64String(S(envelope,"signature")),HashAlgorithmName.SHA256,RSASignaturePadding.Pss)?0:4;
                }
            }catch{return 5;}
        }
        string status="FAIL",code="DRIVER_EXCEPTION";
        try{
            Require(args.Length==1,"ARGS");C=Obj(File.ReadAllText(args[0]));Root=S(C,"root");Pub=Path.Combine(Root,"public");
            Run=S(C,"runId");Attempt=S(C,"attempt");Repo=S(C,"repository");Version=S(C,"version");
            Require(Regex.IsMatch(Repo,"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")&&Regex.IsMatch(Run,"^[0-9]+$")&&Regex.IsMatch(Attempt,"^[0-9]+$"),"RUN_IDENTITY");
            if(S(C,"stage")=="preflight"){
                var watchdog=new Thread(()=>{Thread.Sleep(150000);if(!Finished){
                    Save(Path.Combine(Pub,"done.json"),new {status="FAIL",code="PHASE_DEADLINE_"+Phase,stage="preflight",modelPromptSent=false,rawUIExported=false});
                    Environment.Exit(90);
                }});watchdog.IsBackground=true;watchdog.Start();
            }
            Enter("NATIVE_PROBE_START");Preflight();Enter("NATIVE_PROBE_PASS");
            if(S(C,"stage")=="browser"||S(C,"stage")=="login"||S(C,"stage")=="agent"||S(C,"stage")=="contract"||S(C,"stage")=="legacy-contract"||S(C,"stage")=="broker"||S(C,"stage")=="broker-contract"){
                BrowserProbe=new OwnedBrowser();BrowserProbe.SyntheticOnly=S(C,"stage")=="contract"||S(C,"stage")=="legacy-contract"||S(C,"stage")=="broker-contract";BrowserProbe.Start(Root);
                if(S(C,"stage")!="browser")BrowserProbe.EnableCatalog(Path.Combine(Root,"private","catalog.pfx"));
                Require(Until(()=>{try{return BrowserProbe.Pages().Contains("about:blank");}catch(WebException){return false;}},20),"NEUTRAL_EDGE_CDP_UNAVAILABLE");
                Event("NEUTRAL_EDGE_CDP_READY");
            }
            Enter("OFFICIAL_EXE_LAUNCH");Launch();Enter("OFFICIAL_EXE_STARTED");
            Require(Until(()=>App.MainWindowHandle!=IntPtr.Zero,40),"APP_WINDOW_TIMEOUT");Enter("OFFICIAL_WINDOW_FOUND");
            if(S(C,"stage")=="preflight"){
                Thread.Sleep(5000);ShowWindow(App.MainWindowHandle,5);SetForegroundWindow(App.MainWindowHandle);Thread.Sleep(300);
                RECT r;Require(GetWindowRect(App.MainWindowHandle,out r),"WINDOW_RECT");
                int width=r.right-r.left,height=r.bottom-r.top;
                Require(width>100&&height>100&&width<5000&&height<5000,"WINDOW_DIMENSIONS");
                using(var bitmap=new Bitmap(width,height))using(var g=Graphics.FromImage(bitmap)){
                    g.CopyFromScreen(r.left,r.top,0,0,bitmap.Size);
                    bitmap.Save(Path.Combine(Pub,"prelogin-window.png"),System.Drawing.Imaging.ImageFormat.Png);
                }
                Event("UNAUTHENTICATED_WINDOW_CAPTURED");
            }
            Require(Until(()=>Buttons("暂不配置，进入应用").Count==1||Buttons("登录").Count==1,25),"CHINESE_UI_MISSING");
            if(Buttons("暂不配置，进入应用").Count==1){Button("暂不配置，进入应用");Require(Until(()=>Buttons("暂不配置，进入应用").Count==0,10),"ONBOARDING_NOT_DISMISSED");}
            Event("OFFICIAL_CHINESE_UI_READY");
            if(S(C,"stage")=="preflight"){status="PASS";code="PREFLIGHT_ONLY_NO_LOGIN";return 0;}
            if(S(C,"stage")=="legacy-contract"||S(C,"stage")=="broker-contract"||S(C,"stage")=="broker"){
                // 3019 can remount onboarding after the empty provider catalog
                // resolves. Do not navigate through that overlay into hidden UI.
                Thread.Sleep(2500);
                if(Buttons("暂不配置，进入应用").Count==1){
                    Button("暂不配置，进入应用");Thread.Sleep(1500);
                }
            Require(Buttons("暂不配置，进入应用").Count==0,"LEGACY_ONBOARDING_REOPENED");
            }
            if(S(C,"stage")=="legacy-contract")AddLegacyEmptyKey();
            if(!BrowserProbe.SyntheticOnly||S(C,"stage")=="broker-contract")PublicKey=LoadPublic(S(C,"publicKey"));Challenge=Hex(32);
            if(S(C,"stage").StartsWith("broker",StringComparison.Ordinal)){
                var composers=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Edit&&Name(e).Contains("给 O.R.C.A.")).ToList();
                Require(composers.Count==1,"BROKER_INITIAL_COMPOSER");Click(composers[0],App.MainWindowHandle);
            }
            Button("登录");
            Require(Until(()=>Text(Window()).Contains("等待授权")||Text(Window()).Contains("登录网络不可用")||Text(Window()).Contains("登录服务响应异常"),35),"LOGIN_CLICK_NO_STATE_CHANGE");
            Require(!Text(Window()).Contains("登录网络不可用")&&!Text(Window()).Contains("登录服务响应异常"),"LOGIN_START_FAILED");
            string url=VerifyBrowser();
            Require(Until(()=>Text(Window()).Contains("等待授权"),20),"DEVICE_UI_MISSING");
            var codes=Elements(Window()).Select(Name).Where(n=>Regex.IsMatch(n,"^[A-Z2-9]{4}-[A-Z2-9]{4}$")).Distinct().ToList();
            Require(codes.Count==1&&url=="https://login.aichat.diy/desktop?code="+codes[0],"CODE_URL_MISMATCH");
            if(BrowserProbe.SyntheticOnly){
                AccountUiHash=Sha(Bytes(Challenge+"\0synthetic-account"));BrowserProbe.SyntheticApproved=true;
                bool contractSigned=Until(()=>AccountButtons().Count==1,20);
                Receipt["syntheticOnly"]=true;Receipt["networkUpstreamConnections"]=0;Receipt["contractSignedIn"]=contractSigned;
                string current=Text(Window());Receipt["unknownModelErrorObserved"]=current.Contains("unknown model");
                Receipt["stillShowsLogin"]=Buttons("登录").Count==1;
                Receipt["syntheticCatalogServed"]=BrowserProbe.CatalogReads>0;
                if(S(C,"stage")=="legacy-contract"){
                    Require(contractSigned&&!Convert.ToBoolean(Receipt["unknownModelErrorObserved"]),"LEGACY_EMPTY_KEY_LOGIN_FAILED");
                    Receipt["legacyWorkaroundLoginVerified"]=true;LoggedIn=true;
                }
                else if(Version=="3.0.19")Require(!contractSigned&&Convert.ToBoolean(Receipt["unknownModelErrorObserved"])&&Convert.ToBoolean(Receipt["syntheticCatalogServed"]),"OLD_CONTRACT_NOT_REPRODUCED");
                else {
                    Require(contractSigned,"NEW_CONTRACT_FAILED");LoggedIn=true;
                    if(S(C,"stage")=="broker-contract"){
                        SetupBroker(true);
                        var ctx=new Dictionary<string,object>(BrowserProbe.Broker.Context);ctx["stage"]="broker-identity";ctx["expires"]=Epoch()+300;
                        Save(Path.Combine(Root,"handoff","broker-identity.json"),EncryptValue(new {receiver_public=BrowserProbe.Broker.ReceiverPublic(),offline=true},ctx));
                    }
                    RunSyntheticExchange();
                    ExportSyntheticBody();
                    try{SignOut();Receipt["syntheticLogoutVerified"]=true;}catch{Receipt["syntheticLogoutVerified"]=false;if(S(C,"stage")!="broker-contract")throw;}
                    if(BrowserProbe.Broker!=null){Receipt["brokerSettledRounds"]=BrowserProbe.Broker.Settled;Require(BrowserProbe.Broker.Settled==2,"BROKER_ROUNDS_NOT_SETTLED");}
                }
                status="PASS";code="SYNTHETIC_CONTRACT_ONLY";return 0;
            }
            var context=new Dictionary<string,object>{{"repo",Repo},{"run_id",Run},{"attempt",Attempt},{"version",Version},{"stage","challenge"},{"expires",Epoch()+120}};
            Save(Path.Combine(Root,"handoff","challenge.json"),Encrypt(codes[0],url,context));Event("ENCRYPTED_CHALLENGE_READY");
            if(S(C,"stage")=="browser"){
                Receipt["newDeviceChallengeObserved"]=true;Receipt["accountApprovalSent"]=false;
                Require(Buttons("取消").Count==1,"CANCEL_NOT_UNIQUE");Button("取消");
                Require(Until(()=>Buttons("登录").Count==1,10),"CANCEL_NOT_OBSERVED");
                Receipt["pendingLoginCancelled"]=true;status="PASS";code="BROWSER_CHALLENGE_ONLY";return 0;
            }
            var identity=WaitControl("identity",150);AccountUiHash=S(identity,"account_ui_hash");
            Require(Regex.IsMatch(AccountUiHash,"^[a-f0-9]{64}$"),"ACCOUNT_IDENTITY_HASH_INVALID");
            bool signed=Until(()=>AccountButtons().Count==1,30);
            if(!signed&&Version=="3.0.19"){
                Receipt["initialAccountUiMissing"]=true;
                Receipt["initialModelButtonObserved"]=Elements(Window()).Any(e=>Name(e).Contains("Qwen4"));
                Receipt["initialLoginButtonObserved"]=Buttons("登录").Count==1;
                Receipt["initialUiElementCount"]=Elements(Window()).Count;
                Event("OLD_VERSION_INITIAL_ACCOUNT_UI_MISSING_RESTARTING_PRIVATE_PROFILE");
                TerminateJobObject(Job,0);CloseHandle(Job);Job=IntPtr.Zero;Thread.Sleep(1500);Launch(true);
                Require(Until(()=>App.MainWindowHandle!=IntPtr.Zero,30),"RESTART_WINDOW_MISSING");
                signed=Until(()=>AccountButtons().Count==1,30);Receipt["privateProfileRestartRecovered"]=signed;
            }
            Require(signed,"ACCOUNT_NOT_APPROVED");LoggedIn=true;
            Receipt["ordinaryAccountObserved"]=true;Receipt["approvalMethod"]="external dedicated-account normal approval; no browser password submitted";Event("SIGNED_IN_UI");
            AccountButton();Require(Until(()=>Text(Window()).Contains("Qwen")||Text(Window()).Contains("Chimera")||Text(Window()).Contains("本地"),15),"CATALOG_NOT_OBSERVED");
            Receipt["catalogObserved"]=true;Press(0x1b);
            var labels=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&(Name(e).Contains("Qwen")||Name(e).Contains("Chimera")||Name(e).Contains("本地")))
                .Select(Name).Where(n=>n.Length<180&&!n.Contains("\n")).Distinct().Take(12).ToArray();
            Save(Path.Combine(Pub,"ready.json"),new {run_id=Run,attempt=Attempt,version=Version,approvedAccountMatched=true,signedIn=true,
                defaultBrowserObserved=true,origin="https://login.aichat.diy/desktop",catalogObserved=true,modelLabelCandidates=labels,modelPromptSent=false,
                brokerReturnProof="owned-http-eof-close-sse-v1"});
            if(S(C,"stage")=="broker"){
                SetupBroker(false);
                // This control is identity/model only. It is not a send permit.
                var begin=WaitControl("broker-begin",240);
                Require(S(begin,"account_ui_hash")==AccountUiHash,"BROKER_ACCOUNT");
                string label=S(begin,"model_label");
                var selectedModels=Elements(Window()).Where(e=>e.Current.ControlType==ControlType.Button&&!e.Current.IsOffscreen&&Name(e)==label).ToList();
                Require(selectedModels.Count>=1,"BROKER_SELECTED_MODEL");
                RunSyntheticExchange();
                Receipt["brokerSettledRounds"]=BrowserProbe.Broker.Settled;
                Require(BrowserProbe.Broker.Settled>=2,"BROKER_REAL_ROUNDS_MISSING");
            }
            if(S(C,"stage")=="agent")Agent();
            SignOut();status="PASS";code="REQUESTED_STAGE_COMPLETED";return 0;
        }catch(Exception ex){
            if(C!=null&&S(C,"stage")=="legacy-contract"&&BrowserProbe!=null&&BrowserProbe.LoginTunnels==0&&App!=null){
                try{
                    RECT r;Require(GetWindowRect(App.MainWindowHandle,out r),"WINDOW_RECT");
                    using(var bitmap=new Bitmap(r.right-r.left,r.bottom-r.top))using(var g=Graphics.FromImage(bitmap)){
                        g.CopyFromScreen(r.left,r.top,0,0,bitmap.Size);bitmap.Save(Path.Combine(Pub,"legacy-prelogin.png"),System.Drawing.Imaging.ImageFormat.Png);
                    }
                }catch{}
            }
            Receipt["failureType"]=ex.GetType().Name;Receipt["failurePhase"]=Phase;code=Regex.IsMatch(ex.Message??"","^[A-Z0-9_]+$")?ex.Message:"DRIVER_EXCEPTION";return 2;
        }
        finally{
            Finished=true;
            try{ExportSyntheticBody();}catch{Receipt["syntheticBodyEncryptedExport"]=false;}
            if(LoggedIn&&!LoggedOut){try{if(Sent&&App!=null){SetForegroundWindow(App.MainWindowHandle);Press(0x1b);Thread.Sleep(1500);}SignOut();}catch{Receipt["logoutConfirmed"]=false;}}
            try{ExportSyntheticBody();}catch{Receipt["syntheticBodyEncryptedExport"]=false;}
            if(BrowserProbe!=null){Receipt["ownedEgress"]=new {loginConnectCount=BrowserProbe.LoginTunnels,deniedConnectCount=BrowserProbe.DeniedTunnels,catalogGetCount=BrowserProbe.CatalogReads,catalogDeniedCount=BrowserProbe.CatalogDenials,modelPosts=BrowserProbe.ModelPosts,modelDenied=BrowserProbe.ModelDenied,loginOpaqueTLS=!BrowserProbe.SyntheticOnly,syntheticOnly=BrowserProbe.SyntheticOnly,catalogTLSInspection=S(C,"stage")!="browser",inferenceRouteEnabled=BrowserProbe.AgentEnabled};BrowserProbe.Dispose();}
            if(Job!=IntPtr.Zero){TerminateJobObject(Job,0);CloseHandle(Job);}
            if(Pub!=null){Receipt["status"]=status;Receipt["code"]=code;Receipt["stage"]=S(C,"stage");Receipt["modelPromptSent"]=Sent;Receipt["authenticatedLogout"]=LoggedOut;Receipt["screenshotsExported"]=false;Receipt["rawUIExported"]=false;Save(Path.Combine(Pub,"done.json"),Receipt);}
        }
    }
}
