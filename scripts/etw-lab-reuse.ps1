# Loaded only by the gated, non-system NTFS laboratory collector.
if (!('MigrationETWLabReuse' -as [type])) {
Add-Type -TypeDefinition @'
using System;
using System.ComponentModel;
using System.IO;
using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;

public static class MigrationETWLabReuse {
    public static void Fill(byte[] bytes,byte value) { for(int i=0;i<bytes.Length;i++) bytes[i]=value; }
    [StructLayout(LayoutKind.Sequential)] struct MoveData {
        public IntPtr FileHandle; public long StartingVcn; public long StartingLcn; public uint ClusterCount;
    }
    [StructLayout(LayoutKind.Sequential)] struct Luid { public uint Low; public int High; }
    [StructLayout(LayoutKind.Sequential)] struct Privilege { public uint Count; public Luid Id; public uint Attributes; }
    [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
    static extern SafeFileHandle CreateFile(string path,uint access,uint share,IntPtr security,uint disposition,uint flags,IntPtr template);
    [DllImport("kernel32.dll", SetLastError=true)]
    static extern bool DeviceIoControl(SafeFileHandle handle,uint code,byte[] input,uint inputBytes,[Out] byte[] output,uint outputBytes,out uint returned,IntPtr overlapped);
    [DllImport("kernel32.dll", EntryPoint="DeviceIoControl", SetLastError=true)]
    static extern bool Move(SafeFileHandle handle,uint code,ref MoveData input,uint inputBytes,IntPtr output,uint outputBytes,out uint returned,IntPtr overlapped);
    [DllImport("kernel32.dll")] static extern IntPtr GetCurrentProcess();
    [DllImport("advapi32.dll", SetLastError=true)] static extern bool OpenProcessToken(IntPtr process,uint access,out SafeFileHandle token);
    [DllImport("advapi32.dll", CharSet=CharSet.Unicode, SetLastError=true)] static extern bool LookupPrivilegeValue(string system,string name,out Luid id);
    [DllImport("advapi32.dll", SetLastError=true)] static extern bool AdjustTokenPrivileges(SafeFileHandle token,bool disableAll,ref Privilege state,uint bytes,out Privilege previous,out uint returned);

    public sealed class Extent { public long Lcn; public long Clusters; }
    public sealed class ReuseResult {
        public long OldLcn; public long OldClusters; public long TargetLcn; public uint Clusters;
        public bool MovePerformed; public string StartedUtc; public string CompletedUtc;
    }
    static SafeFileHandle Open(string path,uint access) {
        var handle=CreateFile(path,access,3,IntPtr.Zero,3,0,IntPtr.Zero);
        if(handle.IsInvalid) { int error=Marshal.GetLastWin32Error();handle.Dispose();throw new Win32Exception(error); }
        return handle;
    }
    static Extent First(SafeFileHandle file) {
        byte[] output=new byte[65536];uint returned;
        bool ok=DeviceIoControl(file,0x90073,new byte[8],8,output,(uint)output.Length,out returned,IntPtr.Zero);
        int error=Marshal.GetLastWin32Error();
        if(!ok && error!=234) throw new Win32Exception(error,"Read lab file extents");
        if(returned<32 || BitConverter.ToUInt32(output,0)<1 || BitConverter.ToInt64(output,8)!=0) throw new InvalidDataException("Invalid first extent response.");
        var extent=new Extent { Clusters=BitConverter.ToInt64(output,16), Lcn=BitConverter.ToInt64(output,24) };
        if(extent.Clusters<=0 || extent.Lcn<0) throw new InvalidDataException("Lab file must have an allocated first extent.");
        return extent;
    }
    public static Extent FirstExtent(string path) { using(var file=Open(path,0x80000000)) return First(file); }
    static bool Free(byte[] bitmap,long bitmapLcn,long lcn,uint count) {
        for(long i=lcn;i<lcn+count;i++) {
            long bit=i-bitmapLcn;
            if(bit<0 || 16+bit/8>=bitmap.Length || (bitmap[16+bit/8] & (1<<(int)(bit%8)))!=0) return false;
        }
        return true;
    }
    public static ReuseResult Reuse(string volume,string path,long oldLcn,long oldClusters,uint count) {
        if(!Environment.Is64BitProcess || Marshal.SizeOf(typeof(MoveData))!=32 || Marshal.OffsetOf(typeof(MoveData),"StartingVcn").ToInt32()!=8) throw new InvalidOperationException("64-bit MOVE_FILE_DATA ABI required.");
        if(oldLcn<0 || oldClusters<count || count==0 || count>1024 || oldLcn>long.MaxValue-oldClusters) throw new ArgumentException("Invalid lab reuse range.");
        var result=new ReuseResult { OldLcn=oldLcn, OldClusters=oldClusters, Clusters=count, StartedUtc=DateTime.UtcNow.ToString("o") };
        using(var file=Open(path,0xC0000000)) using(var disk=Open(volume,0xC0000000)) {
            var first=First(file);
            if(first.Clusters<count) throw new InvalidDataException("New lab file lacks a contiguous first extent.");
            long target=-1;
            if(first.Lcn>=oldLcn && first.Lcn+count<=oldLcn+oldClusters) target=first.Lcn;
            else {
                byte[] bitmap=new byte[16+1048576];uint returned;
                bool ok=DeviceIoControl(disk,0x9006f,BitConverter.GetBytes(oldLcn),8,bitmap,(uint)bitmap.Length,out returned,IntPtr.Zero);
                int error=Marshal.GetLastWin32Error();
                if(!ok && error!=234) throw new Win32Exception(error,"Read live allocation state for lab defragmentation");
                if(returned<17) throw new InvalidDataException("Missing lab allocation bitmap.");
                Array.Resize(ref bitmap,(int)returned);
                long bitmapLcn=BitConverter.ToInt64(bitmap,0);
                if(bitmapLcn<0 || bitmapLcn>oldLcn || bitmapLcn%8!=0) throw new InvalidDataException("Invalid rounded bitmap LCN.");
                for(long lcn=oldLcn;lcn<=oldLcn+oldClusters-count;lcn+=count) if(Free(bitmap,bitmapLcn,lcn,count)){target=lcn;break;}
                if(target<0) throw new IOException("No old free cluster range available; reuse scenario was not exercised.");
                SafeFileHandle token;
                if(!OpenProcessToken(GetCurrentProcess(),0x28,out token)) throw new Win32Exception(Marshal.GetLastWin32Error());
                using(token) {
                    Luid id;if(!LookupPrivilegeValue(null,"SeManageVolumePrivilege",out id)) throw new Win32Exception(Marshal.GetLastWin32Error());
                    Privilege enabled=new Privilege {Count=1,Id=id,Attributes=2},previous;uint privilegeBytes;
                    if(!AdjustTokenPrivileges(token,false,ref enabled,16,out previous,out privilegeBytes) || Marshal.GetLastWin32Error()!=0) throw new Win32Exception(Marshal.GetLastWin32Error(),"Enable lab volume privilege");
                    try {
                        MoveData move=new MoveData {FileHandle=file.DangerousGetHandle(),StartingVcn=0,StartingLcn=target,ClusterCount=count};
                        if(!Move(disk,0x90074,ref move,32,IntPtr.Zero,0,out returned,IntPtr.Zero)) throw new Win32Exception(Marshal.GetLastWin32Error(),"Move lab file into its predecessor's freed clusters");
                        result.MovePerformed=true;
                    } finally {
                        Privilege ignored;uint ignoredBytes;
                        if(!AdjustTokenPrivileges(token,false,ref previous,16,out ignored,out ignoredBytes)) throw new Win32Exception(Marshal.GetLastWin32Error(),"Restore lab volume privilege");
                    }
                }
            }
            var after=First(file);
            if(after.Lcn!=target || after.Clusters<count) throw new IOException("Lab reuse did not produce the requested cluster overlap.");
            result.TargetLcn=target;
        }
        result.CompletedUtc=DateTime.UtcNow.ToString("o");return result;
    }
}
'@
}
