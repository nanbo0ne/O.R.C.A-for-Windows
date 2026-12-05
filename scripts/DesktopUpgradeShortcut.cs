using System;
using System.Runtime.InteropServices;
using System.Runtime.InteropServices.ComTypes;
using System.Text;

namespace OrcaUpgradeQA
{
    [ComImport, Guid("00021401-0000-0000-C000-000000000046")]
    internal class ShellLink {}

    // IShellLinkW vtable through SetPath. Never resolve or execute a link.
    [ComImport, InterfaceType(ComInterfaceType.InterfaceIsIUnknown),
     Guid("000214F9-0000-0000-C000-000000000046")]
    internal interface IWideLink
    {
        void GetPath([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder path, int capacity, IntPtr data, uint flags);
        void GetIDList(out IntPtr id);
        void SetIDList(IntPtr id);
        void GetDescription([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder value, int capacity);
        void SetDescription([MarshalAs(UnmanagedType.LPWStr)] string value);
        void GetWorkingDirectory([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder value, int capacity);
        void SetWorkingDirectory([MarshalAs(UnmanagedType.LPWStr)] string value);
        void GetArguments([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder args, int capacity);
        void SetArguments([MarshalAs(UnmanagedType.LPWStr)] string args);
        void GetHotkey(out short hotkey);
        void SetHotkey(short hotkey);
        void GetShowCmd(out int show);
        void SetShowCmd(int show);
        void GetIconLocation([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder path, int capacity, out int index);
        void SetIconLocation([MarshalAs(UnmanagedType.LPWStr)] string path, int index);
        void SetRelativePath([MarshalAs(UnmanagedType.LPWStr)] string path, uint reserved);
        void Resolve(IntPtr hwnd, uint flags);
        void SetPath([MarshalAs(UnmanagedType.LPWStr)] string path);
    }

    public sealed class Shortcut
    {
        public string TargetPath { get; private set; }
        public string Arguments { get; private set; }
        public static void CreateFixture(string filename, string target, string args)
        {
            object link = new ShellLink();
            try
            {
                var native = (IWideLink)link;
                native.SetPath(target);
                native.SetArguments(args);
                ((IPersistFile)link).Save(filename, true);
            }
            finally { Marshal.FinalReleaseComObject(link); }
        }

        public static Shortcut Read(string filename)
        {
            object link = new ShellLink();
            try
            {
                ((IPersistFile)link).Load(filename, 0); // STGM_READ
                var native = (IWideLink)link;
                var path = new StringBuilder(32768);
                var args = new StringBuilder(32768);
                native.GetPath(path, path.Capacity, IntPtr.Zero, 4); // SLGP_RAWPATH
                native.GetArguments(args, args.Capacity);
                return new Shortcut { TargetPath = path.ToString(), Arguments = args.ToString() };
            }
            finally { Marshal.FinalReleaseComObject(link); }
        }
    }
}
